package baidu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/baidu-netdisk/baidu-drive-sdk-go/baidudriver/api"
	"github.com/baidu-netdisk/baidu-drive-sdk-go/baidudriver/scene"
)

// newClient 构造访问网盘的客户端。变量只为测试时替换。
var newClient = func(token string) *api.Client {
	return api.NewClient(api.WithAccessToken(token))
}

// minPollInterval 是轮询授权结果的最小间隔，开放平台要求 5 秒以上。
var minPollInterval = 5 * time.Second

// Session 是一个可用的登录状态：令牌加上访问网盘的客户端。
type Session struct {
	Token *Token
	Scene *scene.Scene
}

// Open 读取令牌，必要时续期，然后返回登录状态。
// 这里的错误都属于“无法开始”：缺少环境变量、未登录、续期失败。
func Open(ctx context.Context, tokenPath string) (*Session, error) {
	creds, err := CredentialsFromEnv()
	if err != nil {
		return nil, err
	}
	tok, err := LoadToken(tokenPath)
	if err != nil {
		return nil, err
	}
	if tok.AccountID == "" {
		return nil, fmt.Errorf("%w: 令牌信息不完整", ErrNotLoggedIn)
	}
	// 刷新令牌是一次性的，续期失败会让登录作废，所以只在确实过期后续期。
	if !time.Now().Before(tok.ExpiresAt) {
		tr, err := creds.Refresh(ctx, tok.RefreshToken)
		if err != nil {
			return nil, fmt.Errorf("续期失败，请重新运行 cdsync login: %w", err)
		}
		tok.AccessToken = tr.AccessToken
		tok.RefreshToken = tr.RefreshToken
		tok.ExpiresAt = time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second)
		if err := tok.Save(tokenPath); err != nil {
			return nil, fmt.Errorf("续期成功但令牌没能写入磁盘，下次若提示续期失败请重新运行 cdsync login: %w", err)
		}
	}
	return &Session{Token: tok, Scene: scene.New(newClient(tok.AccessToken))}, nil
}

// Login 用设备码完成登录并把令牌写入 tokenPath，提示信息写到 out。
func Login(ctx context.Context, tokenPath string, out io.Writer) error {
	creds, err := CredentialsFromEnv()
	if err != nil {
		return err
	}
	dc, err := creds.DeviceCode(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "用户码: %s\n\n请在浏览器打开下面的地址，输入用户码完成授权:\n  %s\n\n等待授权中", dc.UserCode, dc.VerificationURL)

	interval := time.Duration(dc.Interval) * time.Second
	if interval < minPollInterval {
		interval = minPollInterval
	}
	deadline := time.Now().Add(time.Duration(dc.ExpiresIn) * time.Second)
	var tr *tokenResponse
	for {
		if !time.Now().Before(deadline) {
			return errors.New("设备码已过期，请重新运行 cdsync login")
		}
		if err := sleep(ctx, interval); err != nil {
			return err
		}
		tr, err = creds.DeviceToken(ctx, dc.Code)
		if errors.Is(err, ErrAuthorizationPending) {
			fmt.Fprint(out, ".")
			continue
		}
		if err != nil {
			return err
		}
		break
	}

	tok := &Token{
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		ExpiresAt:    time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second),
	}
	client := newClient(tok.AccessToken)
	info, err := client.Nas.UInfo(ctx, nil)
	if err == nil {
		tok.AccountID = strconv.FormatInt(info.UK, 10)
		err = tok.Save(tokenPath)
	}
	if err != nil {
		return fmt.Errorf("登录未完成，请重新运行 cdsync login: %w", err)
	}

	fmt.Fprintf(out, "\n\n登录成功: %s（账号 %s）\n应用目录: %s\n", info.NetdiskName, tok.AccountID, AppDir)
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
