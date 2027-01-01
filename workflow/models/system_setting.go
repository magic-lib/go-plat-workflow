package models

import "time"

// SystemSettingModel 系统设置，对应 wf_system_settings。一行一类设置，value 为该类设置的 JSON。
type SystemSettingModel struct {
	Name      string    `gorm:"column:name;type:varchar(64);primaryKey" json:"name"`
	Value     string    `gorm:"column:value;type:text;not null" json:"-"` // 可能含密钥，不对外输出
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName 返回表名。
func (SystemSettingModel) TableName() string { return "wf_system_settings" }
