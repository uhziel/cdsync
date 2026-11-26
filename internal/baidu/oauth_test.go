package baidu

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// oauthServer 把两个 OAuth 端点都指向一个测试服务器。
func oauthServer(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	oldCode, oldToken := deviceCodeURL, tokenURL
	deviceCodeURL, tokenURL = srv.URL+"/device/code", srv.URL+"/token"
	t.Cleanup(func() {
		deviceCodeURL, tokenURL = oldCode, oldToken
		srv.Close()
	})
}

var creds = Credentials{AppKey: "ak", SecretKey: "s3cret"}

func TestCredentialsFromEnv(t *testing.T) {
	t.Setenv("BAIDU_APP_KEY", "")
	t.Setenv("BAIDU_SECRET_KEY", "")
	if _, err := CredentialsFromEnv(); err == nil {
		t.Fatal("缺少环境变量时应该报错")
	}
	t.Setenv("BAIDU_APP_KEY", "ak")
	if _, err := CredentialsFromEnv(); err == nil {
		t.Fatal("只设置一个环境变量时应该报错")
	}
	t.Setenv("BAIDU_SECRET_KEY", "sk")
	c, err := CredentialsFromEnv()
	if err != nil || c != (Credentials{AppKey: "ak", SecretKey: "sk"}) {
		t.Fatalf("CredentialsFromEnv = %+v, %v", c, err)
	}
}

func TestDeviceCode(t *testing.T) {
	oauthServer(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/device/code" || q.Get("response_type") != "device_code" || q.Get("client_id") != "ak" || q.Get("scope") != "basic,netdisk" {
			t.Errorf("意外的请求: %s %s", r.URL.Path, r.URL.RawQuery)
		}
		w.Write([]byte(`{"device_code":"dc","user_code":"ABCD","verification_url":"https://openapi.baidu.com/device","expires_in":300,"interval":5}`))
	})
	dc, err := creds.DeviceCode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if dc.Code != "dc" || dc.UserCode != "ABCD" || dc.ExpiresIn != 300 || dc.Interval != 5 {
		t.Fatalf("DeviceCode = %+v", dc)
	}
}

func TestDeviceToken_PollsWhilePending(t *testing.T) {
	polls := 0
	oauthServer(t, func(w http.ResponseWriter, r *http.Request) {
		polls++
		if polls < 3 {
			w.Write([]byte(`{"error":"authorization_pending"}`))
			return
		}
		w.Write([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":2592000}`))
	})
	for range 2 {
		if _, err := creds.DeviceToken(context.Background(), "dc"); !errors.Is(err, ErrAuthorizationPending) {
			t.Fatalf("第 %d 次轮询应该得到 ErrAuthorizationPending，得到 %v", polls, err)
		}
	}
	tr, err := creds.DeviceToken(context.Background(), "dc")
	if err != nil || tr.AccessToken != "at" || tr.RefreshToken != "rt" {
		t.Fatalf("DeviceToken = %+v, %v", tr, err)
	}
}

func TestDeviceToken_OAuthErrorIsReported(t *testing.T) {
	oauthServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"error":"expired_token","error_description":"device code expired"}`))
	})
	_, err := creds.DeviceToken(context.Background(), "dc")
	if err == nil || !strings.Contains(err.Error(), "expired_token") {
		t.Fatalf("应该报告 expired_token，得到 %v", err)
	}
}

func TestRefresh_SendsRotatingToken(t *testing.T) {
	oauthServer(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("grant_type") != "refresh_token" || q.Get("refresh_token") != "old-rt" || q.Get("client_id") != "ak" {
			t.Errorf("意外的续期请求: %s", r.URL.RawQuery)
		}
		w.Write([]byte(`{"access_token":"at2","refresh_token":"new-rt","expires_in":2592000}`))
	})
	tr, err := creds.Refresh(context.Background(), "old-rt")
	if err != nil || tr.RefreshToken != "new-rt" {
		t.Fatalf("Refresh = %+v, %v", tr, err)
	}
}

func TestExchange_NeverLeaksSecret(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL + "/token"
	srv.Close() // 连接被拒绝，http 客户端的错误里会带上完整 URL
	old := tokenURL
	tokenURL = url
	t.Cleanup(func() { tokenURL = old })

	_, err := creds.Refresh(context.Background(), "rt")
	if err == nil {
		t.Fatal("连接失败时应该报错")
	}
	if strings.Contains(err.Error(), creds.SecretKey) {
		t.Fatalf("错误信息里泄露了 SecretKey: %v", err)
	}
}
