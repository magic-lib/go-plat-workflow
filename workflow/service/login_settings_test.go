package service

import (
	"errors"
	"testing"
)

func TestMergeLoginSettings(t *testing.T) {
	old := LoginSettings{Mode: LoginModeBoth, BaseURL: "https://a.com", FeishuAppID: "cli_1", FeishuAppSecret: "s1", FeishuTenantKey: "t1"}

	// 同一个应用：密钥留空沿用旧值，企业不变
	got, err := mergeLoginSettings(old, LoginSettings{Mode: LoginModeFeishu, BaseURL: " http://1.2.3.4:8686/ ", FeishuAppID: "cli_1", FeishuTenantKey: "hack"})
	if err != nil {
		t.Fatal(err)
	}
	want := LoginSettings{Mode: LoginModeFeishu, BaseURL: "http://1.2.3.4:8686", FeishuAppID: "cli_1", FeishuAppSecret: "s1", FeishuTenantKey: "t1"}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	// 换应用：清空企业，且不能沿用旧应用的密钥
	got, err = mergeLoginSettings(old, LoginSettings{Mode: LoginModeBoth, BaseURL: "https://a.com", FeishuAppID: "cli_2", FeishuAppSecret: "s2"})
	if err != nil || got.FeishuTenantKey != "" || got.FeishuAppSecret != "s2" {
		t.Fatalf("换应用: %+v %v", got, err)
	}

	for name, in := range map[string]LoginSettings{
		"登录方式不对":    {Mode: "x"},
		"没有 App ID": {Mode: LoginModeFeishu, BaseURL: "https://a.com", FeishuAppSecret: "s"},
		"换应用没填密钥":   {Mode: LoginModeFeishu, BaseURL: "https://a.com", FeishuAppID: "cli_2"},
		"没有访问地址":    {Mode: LoginModeBoth, FeishuAppID: "cli_1"},
		"访问地址带路径":   {Mode: LoginModeBoth, BaseURL: "https://a.com/x", FeishuAppID: "cli_1"},
		"访问地址协议不对":  {Mode: LoginModeBoth, BaseURL: "ftp://a.com", FeishuAppID: "cli_1"},
	} {
		if _, err := mergeLoginSettings(old, in); !errors.Is(err, ErrLoginSettingsInvalid) {
			t.Errorf("%s: 应拒绝，实际 %v", name, err)
		}
	}
	// 只用密码登录时飞书可以不填
	if _, err := mergeLoginSettings(LoginSettings{}, LoginSettings{Mode: LoginModePassword}); err != nil {
		t.Errorf("仅密码: %v", err)
	}
}
