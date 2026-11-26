package baidu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// 开放平台 OAuth 端点。变量只为测试时替换。
var (
	deviceCodeURL = "https://openapi.baidu.com/oauth/2.0/device/code"
	tokenURL      = "https://openapi.baidu.com/oauth/2.0/token"
)

const (
	oauthScope     = "basic,netdisk"
	oauthUserAgent = "pan.baidu.com"
)

// ErrAuthorizationPending 表示用户还没完成授权，应继续轮询。
var ErrAuthorizationPending = errors.New("等待用户授权")

var oauthClient = &http.Client{Timeout: 30 * time.Second}

// Credentials 是开放平台应用的身份。
type Credentials struct {
	AppKey    string
	SecretKey string
}

// CredentialsFromEnv 读取 BAIDU_APP_KEY 和 BAIDU_SECRET_KEY。
func CredentialsFromEnv() (Credentials, error) {
	c := Credentials{
		AppKey:    os.Getenv("BAIDU_APP_KEY"),
		SecretKey: os.Getenv("BAIDU_SECRET_KEY"),
	}
	if c.AppKey == "" || c.SecretKey == "" {
		return Credentials{}, errors.New("请先设置环境变量 BAIDU_APP_KEY 和 BAIDU_SECRET_KEY")
	}
	return c, nil
}

// DeviceCode 是设备码授权的第一步返回的内容。
type DeviceCode struct {
	Code            string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURL string `json:"verification_url"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// tokenResponse 是换令牌与续期的共同响应。
type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	ExpiresIn        int    `json:"expires_in"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// DeviceCode 申请设备码。
func (c Credentials) DeviceCode(ctx context.Context) (*DeviceCode, error) {
	q := url.Values{
		"response_type": {"device_code"},
		"client_id":     {c.AppKey},
		"scope":         {oauthScope},
	}
	var dc DeviceCode
	if err := oauthGet(ctx, deviceCodeURL+"?"+q.Encode(), &dc); err != nil {
		return nil, fmt.Errorf("获取设备码失败: %w", err)
	}
	if dc.Code == "" || dc.UserCode == "" || dc.VerificationURL == "" {
		return nil, errors.New("获取设备码失败: 接口返回的内容不完整")
	}
	return &dc, nil
}

// DeviceToken 用设备码换取令牌；用户尚未授权时返回 ErrAuthorizationPending。
func (c Credentials) DeviceToken(ctx context.Context, deviceCode string) (*tokenResponse, error) {
	return c.exchange(ctx, url.Values{
		"grant_type": {"device_token"},
		"code":       {deviceCode},
	})
}

// Refresh 用刷新令牌换新令牌。
func (c Credentials) Refresh(ctx context.Context, refreshToken string) (*tokenResponse, error) {
	return c.exchange(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
}

func (c Credentials) exchange(ctx context.Context, q url.Values) (*tokenResponse, error) {
	q.Set("client_id", c.AppKey)
	q.Set("client_secret", c.SecretKey)
	var tr tokenResponse
	if err := oauthGet(ctx, tokenURL+"?"+q.Encode(), &tr); err != nil {
		// http 的错误里带完整 URL，不能把 SecretKey 原样打给用户。
		return nil, errors.New(strings.ReplaceAll(err.Error(), c.SecretKey, "***"))
	}
	switch tr.Error {
	case "":
	case "authorization_pending", "slow_down":
		return nil, ErrAuthorizationPending
	default:
		if tr.ErrorDescription != "" {
			return nil, fmt.Errorf("%s: %s", tr.Error, tr.ErrorDescription)
		}
		return nil, errors.New(tr.Error)
	}
	if tr.AccessToken == "" {
		return nil, errors.New("接口没有返回 access_token")
	}
	return &tr, nil
}

func oauthGet(ctx context.Context, rawURL string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", oauthUserAgent)
	resp, err := oauthClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("无法解析响应 (HTTP %d)", resp.StatusCode)
	}
	return nil
}
