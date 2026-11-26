package baidu

import (
	"time"

	"github.com/baidu-netdisk/baidu-drive-sdk-go/baidudriver/api"
)

// SetTestEndpoints 把 OAuth 端点和网盘地址指向测试服务器，并缩短登录轮询间隔。
// 返回的函数恢复原状。只供测试使用。
func SetTestEndpoints(oauthBase, apiBase string) (restore func()) {
	oldCode, oldToken := deviceCodeURL, tokenURL
	oldClient, oldInterval := newClient, minPollInterval
	deviceCodeURL, tokenURL = oauthBase+"/device/code", oauthBase+"/token"
	newClient = func(token string) *api.Client {
		return api.NewClient(api.WithBaseURL(apiBase), api.WithAccessToken(token))
	}
	minPollInterval = time.Millisecond
	return func() {
		deviceCodeURL, tokenURL = oldCode, oldToken
		newClient, minPollInterval = oldClient, oldInterval
	}
}
