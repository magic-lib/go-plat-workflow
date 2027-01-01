package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// 登录方式
const (
	LoginModePassword = "password" // 仅账号密码（默认）
	LoginModeFeishu   = "feishu"   // 仅飞书；管理员仍可用密码登录，避免飞书配错后没人进得去
	LoginModeBoth     = "both"     // 两种都可以
)

const loginSettingName = "login"

// loginSettingsTTL 登录设置的缓存时长：本实例保存后立即生效，其它实例最多晚这么久。
const loginSettingsTTL = 30 * time.Second

// ErrLoginSettingsInvalid 登录设置填写有误。
var ErrLoginSettingsInvalid = errors.New("登录设置有误")

// ErrFeishuTenantMismatch 登录的飞书用户不属于本企业。
var ErrFeishuTenantMismatch = errors.New("该飞书账号不属于本企业")

// LoginSettings 登录设置。
type LoginSettings struct {
	Mode            string `json:"mode"`
	BaseURL         string `json:"base_url"` // 站点访问地址，用来拼飞书回调地址，如 https://flow.example.com
	FeishuAppID     string `json:"feishu_app_id"`
	FeishuAppSecret string `json:"feishu_app_secret"`
	// FeishuTenantKey 允许登录的企业，由第一个登录成功的飞书用户确定，换应用时清空重新确定
	FeishuTenantKey string `json:"feishu_tenant_key"`
}

// FeishuEnabled 是否可以用飞书登录。
func (s LoginSettings) FeishuEnabled() bool {
	return s.Mode == LoginModeFeishu || s.Mode == LoginModeBoth
}

// PasswordEnabled 普通用户是否可以用账号密码登录。
func (s LoginSettings) PasswordEnabled() bool {
	return s.Mode != LoginModeFeishu
}

type loginSettingsCache struct {
	mu       sync.Mutex
	value    LoginSettings
	loadedAt time.Time
}

func parseLoginSettings(raw string) (LoginSettings, error) {
	s := LoginSettings{Mode: LoginModePassword}
	if raw == "" {
		return s, nil
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return s, fmt.Errorf("parse login settings: %w", err)
	}
	return s, nil
}

// GetLoginSettings 读取登录设置（带缓存）。读库失败时沿用上一次的值，避免数据库抖动时登录方式变来变去。
func (s *WorkflowService) GetLoginSettings(ctx context.Context) (LoginSettings, error) {
	c := &s.loginSettings
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loadedAt.IsZero() && time.Since(c.loadedAt) < loginSettingsTTL {
		return c.value, nil
	}
	raw, err := s.systemSettingRepo.Get(ctx, loginSettingName)
	if err == nil {
		var v LoginSettings
		if v, err = parseLoginSettings(raw); err == nil {
			c.value, c.loadedAt = v, time.Now()
			return v, nil
		}
	}
	if c.loadedAt.IsZero() {
		return LoginSettings{}, err
	}
	log.Warn().Err(err).Msg("load login settings failed, use cached value")
	return c.value, nil
}

func (s *WorkflowService) updateLoginSettings(ctx context.Context, change func(old LoginSettings) (LoginSettings, error)) error {
	err := s.systemSettingRepo.Update(ctx, loginSettingName, func(raw string) (string, error) {
		old, err := parseLoginSettings(raw)
		if err != nil {
			return "", err
		}
		v, err := change(old)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(v)
		return string(b), err
	})
	if err != nil {
		return err
	}
	s.loginSettings.mu.Lock()
	s.loginSettings.loadedAt = time.Time{}
	s.loginSettings.mu.Unlock()
	return nil
}

// SaveLoginSettings 保存登录设置。App Secret 留空表示不修改。
func (s *WorkflowService) SaveLoginSettings(ctx context.Context, in LoginSettings) error {
	return s.updateLoginSettings(ctx, func(old LoginSettings) (LoginSettings, error) {
		return mergeLoginSettings(old, in)
	})
}

func mergeLoginSettings(old, in LoginSettings) (LoginSettings, error) {
	out := LoginSettings{
		Mode:            in.Mode,
		BaseURL:         strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"),
		FeishuAppID:     strings.TrimSpace(in.FeishuAppID),
		FeishuAppSecret: strings.TrimSpace(in.FeishuAppSecret),
	}
	if out.Mode != LoginModePassword && out.Mode != LoginModeFeishu && out.Mode != LoginModeBoth {
		return out, fmt.Errorf("%w：不支持的登录方式 %q", ErrLoginSettingsInvalid, out.Mode)
	}
	if out.FeishuAppID == old.FeishuAppID {
		out.FeishuTenantKey = old.FeishuTenantKey
		if out.FeishuAppSecret == "" {
			out.FeishuAppSecret = old.FeishuAppSecret
		}
	}
	if out.BaseURL != "" {
		u, err := url.Parse(out.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return out, fmt.Errorf("%w：站点访问地址要以 http:// 或 https:// 开头，只填到域名或端口", ErrLoginSettingsInvalid)
		}
	}
	if out.FeishuEnabled() {
		switch {
		case out.FeishuAppID == "":
			return out, fmt.Errorf("%w：启用飞书登录要填写 App ID", ErrLoginSettingsInvalid)
		case out.FeishuAppSecret == "":
			return out, fmt.Errorf("%w：启用飞书登录要填写 App Secret（更换 App ID 后需要重新填写）", ErrLoginSettingsInvalid)
		case out.BaseURL == "":
			return out, fmt.Errorf("%w：启用飞书登录要填写站点访问地址", ErrLoginSettingsInvalid)
		}
	}
	return out, nil
}

// CheckFeishuTenant 检查飞书用户所属企业。还没确定企业时，记下这个用户的企业，以后只允许同一企业的人登录。
func (s *WorkflowService) CheckFeishuTenant(ctx context.Context, appID, tenantKey string) error {
	if tenantKey == "" {
		return ErrFeishuTenantMismatch
	}
	return s.updateLoginSettings(ctx, func(old LoginSettings) (LoginSettings, error) {
		if old.FeishuAppID != appID {
			return old, fmt.Errorf("%w：飞书应用刚刚更换，请重新登录", ErrLoginSettingsInvalid)
		}
		if old.FeishuTenantKey == "" {
			old.FeishuTenantKey = tenantKey
		}
		if old.FeishuTenantKey != tenantKey {
			return old, ErrFeishuTenantMismatch
		}
		return old, nil
	})
}
