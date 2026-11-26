package baidu

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baidu-netdisk/baidu-drive-sdk-go/baidudriver/api"
)

func tokenPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "token.json")
}

func setEnv(t *testing.T) {
	t.Helper()
	t.Setenv("BAIDU_APP_KEY", "ak")
	t.Setenv("BAIDU_SECRET_KEY", "sk")
}

func saveToken(t *testing.T, path string, expiresAt time.Time) {
	t.Helper()
	tok := &Token{AccessToken: "at", RefreshToken: "old-rt", ExpiresAt: expiresAt, AccountID: "42"}
	if err := tok.Save(path); err != nil {
		t.Fatal(err)
	}
}

func TestOpen_RequiresEnvAndLogin(t *testing.T) {
	t.Setenv("BAIDU_APP_KEY", "")
	t.Setenv("BAIDU_SECRET_KEY", "")
	if _, err := Open(context.Background(), tokenPath(t)); err == nil {
		t.Fatal("缺少环境变量时应该报错")
	}
	setEnv(t)
	if _, err := Open(context.Background(), tokenPath(t)); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("没有令牌文件时应该得到 ErrNotLoggedIn，得到 %v", err)
	}
}

func TestOpen_ValidTokenMakesNoRequest(t *testing.T) {
	setEnv(t)
	calls := 0
	oauthServer(t, func(w http.ResponseWriter, r *http.Request) { calls++ })
	path := tokenPath(t)
	saveToken(t, path, time.Now().Add(time.Hour))

	sess, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("令牌没过期时不应该续期，却发出了 %d 个请求", calls)
	}
	if sess.Token.AccountID != "42" || sess.Scene == nil {
		t.Errorf("Session = %+v", sess.Token)
	}
}

func TestOpen_RefreshesExpiredTokenAndRotates(t *testing.T) {
	setEnv(t)
	oauthServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"access_token":"at2","refresh_token":"new-rt","expires_in":2592000}`))
	})
	path := tokenPath(t)
	saveToken(t, path, time.Now().Add(-time.Minute))

	sess, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Token.AccessToken != "at2" {
		t.Errorf("没有换用新的 access_token: %+v", sess.Token)
	}
	// 刷新令牌是一次性的，新令牌必须在发出任何网盘请求之前落盘。
	onDisk, err := LoadToken(path)
	if err != nil {
		t.Fatal(err)
	}
	if onDisk.RefreshToken != "new-rt" || !onDisk.ExpiresAt.After(time.Now().Add(29*24*time.Hour)) {
		t.Errorf("磁盘上的令牌没有更新: %+v", onDisk)
	}
}

func TestOpen_FailedRefreshKeepsTokenFile(t *testing.T) {
	setEnv(t)
	oauthServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"error":"invalid_grant","error_description":"refresh token expired"}`))
	})
	path := tokenPath(t)
	saveToken(t, path, time.Now().Add(-time.Minute))

	_, err := Open(context.Background(), path)
	if err == nil || !strings.Contains(err.Error(), "cdsync login") {
		t.Fatalf("续期失败应该提示重新登录，得到 %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("续期失败不应该删除令牌文件: %v", err)
	}
}

// fakeAPI 模拟登录后要调用的网盘接口。
func fakeAPI(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	old := newClient
	newClient = func(token string) *api.Client {
		return api.NewClient(api.WithBaseURL(srv.URL), api.WithAccessToken(token))
	}
	t.Cleanup(func() {
		newClient = old
		srv.Close()
	})
}

// fastLogin 把设备码返回和令牌轮询都指向测试服务器，并缩短轮询间隔。
func fastLogin(t *testing.T, pending int) *int {
	t.Helper()
	polls := 0
	oauthServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/device/code" {
			w.Write([]byte(`{"device_code":"dc","user_code":"ABCD","verification_url":"https://openapi.baidu.com/device","expires_in":300,"interval":0}`))
			return
		}
		polls++
		if polls <= pending {
			w.Write([]byte(`{"error":"authorization_pending"}`))
			return
		}
		w.Write([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":2592000}`))
	})
	old := minPollInterval
	minPollInterval = time.Millisecond
	t.Cleanup(func() { minPollInterval = old })
	return &polls
}

func TestLogin(t *testing.T) {
	setEnv(t)
	polls := fastLogin(t, 1)
	fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("method") != "uinfo" {
			t.Errorf("登录后只需要取一次用户信息，却请求了: %s %s", r.URL.Path, r.URL.RawQuery)
			w.Write([]byte(`{"errno":-1}`))
			return
		}
		w.Write([]byte(`{"errno":0,"uk":42,"netdisk_name":"nick"}`))
	})

	path := tokenPath(t)
	var out strings.Builder
	if err := Login(context.Background(), path, &out); err != nil {
		t.Fatal(err)
	}
	if *polls != 2 {
		t.Errorf("应该轮询到授权为止，共 %d 次", *polls)
	}
	for _, want := range []string{"用户码: ABCD", "https://openapi.baidu.com/device", "登录成功: nick", "/apps/cdsync"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("登录输出里缺少 %q:\n%s", want, out.String())
		}
	}
	tok, err := LoadToken(path)
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccountID != "42" || tok.RefreshToken != "rt" || tok.AccessToken != "at" {
		t.Errorf("保存的令牌 = %+v", tok)
	}
}

func TestLogin_UserInfoFailureLeavesNoToken(t *testing.T) {
	setEnv(t)
	fastLogin(t, 0)
	fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"errno":-6,"errmsg":"access denied"}`))
	})

	path := tokenPath(t)
	err := Login(context.Background(), path, &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "重新运行 cdsync login") {
		t.Fatalf("取不到用户信息时应该提示重新登录，得到 %v", err)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("登录未完成时不应留下不完整的令牌文件: %v", statErr)
	}
}
