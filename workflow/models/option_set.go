package models

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// OptionSetModel 公共可选值，对应 wf_option_sets 表。删除为物理删除，key 可以重新使用。
type OptionSetModel struct {
	ID        uint      `gorm:"primaryKey;autoIncrement" json:"id"`
	Project   string    `gorm:"column:project;type:varchar(128);not null;uniqueIndex:uk_project_set_key,priority:1" json:"project"`
	SetKey    string    `gorm:"column:set_key;type:varchar(64);not null;uniqueIndex:uk_project_set_key,priority:2" json:"set_key"`
	Name      string    `gorm:"column:name;type:varchar(128);not null" json:"name"`
	Remark    string    `gorm:"column:remark;type:varchar(512);not null;default:''" json:"remark"`
	Options   string    `gorm:"column:options;type:text;not null" json:"options"`
	Version   int       `gorm:"column:version;not null;default:1" json:"version"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName 返回表名。
func (OptionSetModel) TableName() string {
	return "wf_option_sets"
}

// ToDef 转换为 OptionSetDef。
func (m *OptionSetModel) ToDef() (*workflow.OptionSetDef, error) {
	def := &workflow.OptionSetDef{
		Project: m.Project, Key: m.SetKey, Name: m.Name, Remark: m.Remark,
		Version: m.Version, UpdatedAt: m.UpdatedAt,
	}
	if err := json.Unmarshal([]byte(m.Options), &def.Options); err != nil {
		return nil, fmt.Errorf("parse option set %s: %w", m.SetKey, err)
	}
	return def, nil
}
