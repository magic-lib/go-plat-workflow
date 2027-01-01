package repo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/magic-lib/go-plat-workflow/workflow/models"
	"gorm.io/gorm"
)

// UserRepo 用户、会话与项目授权的数据访问层。
type UserRepo struct {
	db *gorm.DB
}

// NewUserRepo 创建用户仓储实例。
func NewUserRepo(db *gorm.DB) *UserRepo {
	return &UserRepo{db: db}
}

// ============================================================
// 用户
// ============================================================

// CreateUser 创建用户（密码需在外部预先哈希后写入 PasswordHash）。
func (r *UserRepo) CreateUser(ctx context.Context, m *models.UserModel) (uint, error) {
	if err := r.db.WithContext(ctx).Create(m).Error; err != nil {
		return 0, err
	}
	return m.ID, nil
}

// GetUserByUsername 按用户名查询用户（含已软删）。
func (r *UserRepo) GetUserByUsername(ctx context.Context, username string) (*models.UserModel, error) {
	var m models.UserModel
	if err := r.db.WithContext(ctx).Where("username = ?", username).First(&m).Error; err != nil {
		return nil, err
	}
	return &m, nil
}

// GetUserByID 按 ID 查询用户。
func (r *UserRepo) GetUserByID(ctx context.Context, id uint) (*models.UserModel, error) {
	var m models.UserModel
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&m).Error; err != nil {
		return nil, err
	}
	return &m, nil
}

// CountUsers 返回未软删用户总数（用于种子判断）。
func (r *UserRepo) CountUsers(ctx context.Context) (int64, error) {
	var c int64
	if err := r.db.WithContext(ctx).Model(&models.UserModel{}).Count(&c).Error; err != nil {
		return 0, err
	}
	return c, nil
}

// ListUsers 列出所有未软删用户（不含密码哈希）。
func (r *UserRepo) ListUsers(ctx context.Context) ([]*models.UserModel, error) {
	var list []*models.UserModel
	if err := r.db.WithContext(ctx).Order("id asc").Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

// UpdateUser 更新用户（部分字段）。
func (r *UserRepo) UpdateUser(ctx context.Context, m *models.UserModel) error {
	return r.db.WithContext(ctx).Model(m).Where("id = ?", m.ID).Updates(map[string]interface{}{
		"nickname":      m.Nickname,
		"role":          m.Role,
		"status":        m.Status,
		"password_hash": m.PasswordHash,
		"updated_at":    time.Now(),
	}).Error
}

// ErrFeishuBound 飞书账号或当前账号已经绑定过。
var ErrFeishuBound = errors.New("飞书绑定冲突")

// getFeishuUser 按飞书用户标识查询；没有时返回 nil。
func (r *UserRepo) getFeishuUser(ctx context.Context, feishuID string) (*models.UserModel, error) {
	var m models.UserModel
	err := r.db.WithContext(ctx).Where("feishu_id = ?", feishuID).First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// FindOrCreateFeishuUser 按飞书用户标识取用户，没有则注册一个普通用户（无密码、无项目权限），第二个返回值表示是否新注册。
// 用户名用飞书姓名，重名时加数字后缀；已删除的用户名也算占用，避免新用户顶着别人的名字。
func (r *UserRepo) FindOrCreateFeishuUser(ctx context.Context, feishuID, name string) (*models.UserModel, bool, error) {
	if u, err := r.getFeishuUser(ctx, feishuID); err != nil || u != nil {
		return u, false, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "飞书用户"
	}
	if rs := []rune(name); len(rs) > 100 {
		name = string(rs[:100])
	}
	var createErr error
	for i := 1; i <= 100; i++ {
		username := name
		if i > 1 {
			username += strconv.Itoa(i)
		}
		var used int64
		if err := r.db.WithContext(ctx).Unscoped().Model(&models.UserModel{}).Where("username = ?", username).Count(&used).Error; err != nil {
			return nil, false, err
		}
		if used > 0 {
			continue
		}
		m := &models.UserModel{Username: username, Nickname: name, Role: "viewer", Status: 1, FeishuID: &feishuID}
		if createErr = r.db.WithContext(ctx).Create(m).Error; createErr == nil {
			return m, true, nil
		}
		// 同一个人同时登录两次，另一个请求已经注册好
		if u, err := r.getFeishuUser(ctx, feishuID); err != nil || u != nil {
			return u, false, err
		}
	}
	if createErr == nil {
		createErr = errors.New("重名用户过多: " + name)
	}
	return nil, false, createErr
}

// BindFeishu 把飞书用户绑定到已有账号。
func (r *UserRepo) BindFeishu(ctx context.Context, id uint, feishuID string) error {
	owner, err := r.getFeishuUser(ctx, feishuID)
	if err != nil {
		return err
	}
	if owner != nil {
		if owner.ID == id {
			return nil
		}
		return fmt.Errorf("%w：该飞书账号已经在用用户「%s」，请联系管理员删除那个用户后再绑定", ErrFeishuBound, owner.Username)
	}
	res := r.db.WithContext(ctx).Model(&models.UserModel{}).Where("id = ? AND feishu_id IS NULL", id).Update("feishu_id", feishuID)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("%w：当前账号已经绑定了其它飞书账号", ErrFeishuBound)
	}
	return nil
}

// DeleteUser 软删用户（同时清理其项目授权）。解除飞书绑定，这个飞书账号以后可以重新注册或绑定到别的用户。
func (r *UserRepo) DeleteUser(ctx context.Context, id uint) error {
	if err := r.db.WithContext(ctx).Model(&models.UserModel{}).Where("id = ?", id).
		Updates(map[string]any{"feishu_id": nil, "deleted_at": time.Now()}).Error; err != nil {
		return err
	}
	return r.db.WithContext(ctx).Where("user_id = ?", id).Delete(&models.UserProjectModel{}).Error
}

// ============================================================
// 会话
// ============================================================

// hashSessionToken 会话 token 入库前做 sha256：库里只存摘要，库被读走也无法直接冒用会话。
func hashSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreateSession 写入一条登录会话（m.Token 传原始 token，入库的是其摘要）。
func (r *UserRepo) CreateSession(ctx context.Context, m *models.UserSessionModel) error {
	row := *m
	row.Token = hashSessionToken(m.Token)
	if err := r.db.WithContext(ctx).Create(&row).Error; err != nil {
		return err
	}
	m.ID = row.ID
	return nil
}

// GetSession 按 token 查询未过期会话（带用户联表）。
func (r *UserRepo) GetSession(ctx context.Context, token string) (*models.UserSessionModel, *models.UserModel, error) {
	var s models.UserSessionModel
	if err := r.db.WithContext(ctx).Where("token = ? AND expires_at > ?", hashSessionToken(token), time.Now()).First(&s).Error; err != nil {
		return nil, nil, err
	}
	var u models.UserModel
	if err := r.db.WithContext(ctx).Where("id = ?", s.UserID).First(&u).Error; err != nil {
		return nil, nil, err
	}
	return &s, &u, nil
}

// DeleteSession 删除单条会话（登出）。
func (r *UserRepo) DeleteSession(ctx context.Context, token string) error {
	return r.db.WithContext(ctx).Where("token = ?", hashSessionToken(token)).Delete(&models.UserSessionModel{}).Error
}

// DeleteUserSessions 删除某用户的全部会话（改密码、重置密码后让旧会话失效）；exceptToken 非空时保留该会话。
func (r *UserRepo) DeleteUserSessions(ctx context.Context, userID uint, exceptToken string) error {
	q := r.db.WithContext(ctx).Where("user_id = ?", userID)
	if exceptToken != "" {
		q = q.Where("token <> ?", hashSessionToken(exceptToken))
	}
	return q.Delete(&models.UserSessionModel{}).Error
}

// DeleteExpiredSessions 清理过期会话（定时任务调用）。
func (r *UserRepo) DeleteExpiredSessions(ctx context.Context) error {
	return r.db.WithContext(ctx).Where("expires_at <= ?", time.Now()).Delete(&models.UserSessionModel{}).Error
}

// ============================================================
// 用户-项目授权
// ============================================================

// BindProject 绑定用户对某项目的访问权限（幂等 upsert）。
// role 为项目级角色：viewer=只读，editor=管理；空值默认 viewer。
// 注意：查询用 Unscoped 以兼容软删除记录（UnbindProject 为软删除），
// 避免「先解绑再绑定」时因唯一索引被软删除记录占用而 Create 冲突。
func (r *UserRepo) BindProject(ctx context.Context, userID uint, project string, role string) error {
	if role == "" {
		role = "viewer"
	}
	var existing models.UserProjectModel
	err := r.db.WithContext(ctx).Unscoped().
		Where("user_id = ? AND project = ?", userID, project).First(&existing).Error
	if err == nil {
		// 已存在（含软删除）：恢复并更新 role
		updates := map[string]any{"role": role, "deleted_at": nil}
		if existing.Role == role && existing.DeletedAt.Valid == false {
			return nil
		}
		return r.db.WithContext(ctx).Unscoped().Model(&models.UserProjectModel{}).
			Where("id = ?", existing.ID).Updates(updates).Error
	}
	if err != gorm.ErrRecordNotFound {
		return err
	}
	return r.db.WithContext(ctx).Create(&models.UserProjectModel{
		UserID:  userID,
		Project: project,
		Role:    role,
	}).Error
}

// UnbindProject 解绑用户对某项目的访问权限。
func (r *UserRepo) UnbindProject(ctx context.Context, userID uint, project string) error {
	return r.db.WithContext(ctx).Where("user_id = ? AND project = ?", userID, project).
		Delete(&models.UserProjectModel{}).Error
}

// ListProjectsByUser 列出用户被授权的项目列表（admin 不走此表）。
func (r *UserRepo) ListProjectsByUser(ctx context.Context, userID uint) ([]string, error) {
	var projects []string
	if err := r.db.WithContext(ctx).Model(&models.UserProjectModel{}).
		Where("user_id = ?", userID).Pluck("project", &projects).Error; err != nil {
		return nil, err
	}
	return projects, nil
}

// GetProjectRole 返回用户对某项目的角色（viewer/editor）；未授权返回空字符串。
func (r *UserRepo) GetProjectRole(ctx context.Context, userID uint, project string) (string, error) {
	var m models.UserProjectModel
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND project = ?", userID, project).First(&m).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return "", nil
		}
		return "", err
	}
	return m.Role, nil
}

// ListProjectRolesByUser 返回用户被授权项目及其角色映射（project -> role）。
func (r *UserRepo) ListProjectRolesByUser(ctx context.Context, userID uint) (map[string]string, error) {
	var list []models.UserProjectModel
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).Find(&list).Error; err != nil {
		return nil, err
	}
	m := make(map[string]string, len(list))
	for _, it := range list {
		m[it.Project] = it.Role
	}
	return m, nil
}

// ListUsersByProject 列出被授权访问某项目的用户 ID 列表。
func (r *UserRepo) ListUsersByProject(ctx context.Context, project string) ([]uint, error) {
	var ids []uint
	if err := r.db.WithContext(ctx).Model(&models.UserProjectModel{}).
		Where("project = ?", project).Pluck("user_id", &ids).Error; err != nil {
		return nil, err
	}
	return ids, nil
}
