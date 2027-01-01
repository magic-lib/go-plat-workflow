package repo

import (
	"context"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/magic-lib/go-plat-workflow/workflow/models"
)

// SystemSettingRepo 系统设置仓储。
type SystemSettingRepo struct {
	db *gorm.DB
}

// NewSystemSettingRepo 创建系统设置仓储实例。
func NewSystemSettingRepo(db *gorm.DB) *SystemSettingRepo {
	return &SystemSettingRepo{db: db}
}

// Get 读取一类设置；没有保存过时返回空字符串。
func (r *SystemSettingRepo) Get(ctx context.Context, name string) (string, error) {
	return getSystemSetting(r.db.WithContext(ctx), name)
}

// Update 在事务里锁住该行，由 change 根据旧值算出新值后保存，避免同时修改时互相覆盖。
func (r *SystemSettingRepo) Update(ctx context.Context, name string, change func(old string) (string, error)) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		old, err := getSystemSetting(tx.Clauses(clause.Locking{Strength: "UPDATE"}), name)
		if err != nil {
			return err
		}
		value, err := change(old)
		if err != nil || value == old {
			return err
		}
		return tx.Clauses(clause.OnConflict{DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"})}).
			Create(&models.SystemSettingModel{Name: name, Value: value}).Error
	})
}

func getSystemSetting(db *gorm.DB, name string) (string, error) {
	var m models.SystemSettingModel
	err := db.Where("name = ?", name).First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	return m.Value, err
}
