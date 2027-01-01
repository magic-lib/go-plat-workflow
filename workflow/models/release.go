package models

import (
	"time"

	"gorm.io/gorm"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// RootChainReleaseModel 根链发布版本持久化模型，对应 wf_root_chain_releases 表。
// 每次发布生成一条快照记录，is_current=true 的版本为生产环境当前使用版本。
// 当前生效和标记稳定的版本内容不可修改；其他版本可以直接编辑保存，保存后为编辑中（is_editing），重新发布后才能设为生效。
type RootChainReleaseModel struct {
	ID                    uint   `gorm:"primaryKey;autoIncrement" json:"id"`
	Project               string `gorm:"column:project;type:varchar(128);uniqueIndex:uk_project_chain_version,priority:1;not null;index" json:"project"`
	ChainID               string `gorm:"column:chain_id;type:varchar(128);uniqueIndex:uk_project_chain_version,priority:2;not null;index" json:"chain_id"`
	Version               string `gorm:"column:version;type:varchar(32);uniqueIndex:uk_project_chain_version,priority:3;not null" json:"version"`
	Name                  string `gorm:"type:varchar(255);not null" json:"name"`
	Description           string `gorm:"type:varchar(512)" json:"description"`
	DSLJSON               string `gorm:"type:json;not null" json:"dsl_json"`
	NodeIDs               string `gorm:"column:node_ids;type:text" json:"node_ids"`
	SubChainIDs           string `gorm:"column:sub_chain_ids;type:text" json:"sub_chain_ids"`
	ConnectionsData       string `gorm:"column:connections_data;type:text" json:"connections_data"`
	NodeParamOverrides    string `gorm:"column:node_param_overrides;type:text" json:"node_param_overrides"`
	NodeCollapseOverrides string `gorm:"column:node_collapse_overrides;type:text" json:"node_collapse_overrides"`
	// RootResponses 根节点返回值定义 JSON（[]workflow.RootResponseItem），发布时快照
	RootResponses string `gorm:"column:root_responses;type:text" json:"root_responses"`
	IsCurrent     bool   `gorm:"column:is_current;default:false;index" json:"is_current"`
	// IsStable 是否标记为线上稳定版本；StableNote 稳定版本备注。标记 / 取消只改这两列，不改快照内容
	IsStable   bool   `gorm:"column:is_stable;default:false" json:"is_stable"`
	StableNote string `gorm:"column:stable_note;type:varchar(512)" json:"stable_note"`
	// IsEditing 编辑中：直接保存后为 true，重新发布后为 false
	IsEditing   bool      `gorm:"column:is_editing;not null;default:false" json:"is_editing"`
	PublishedAt time.Time `gorm:"column:published_at;not null" json:"published_at"`
	// LastSubNo 已删除的直接子版本的最大序号（20 下删过 20.3 则为 3），只增不减，作用同 RootChainModel.LastReleaseNo
	LastSubNo int `gorm:"column:last_sub_no;not null;default:0" json:"last_sub_no"`
	// EffectiveAt 最近一次设为生效的时间；从未生效或加这一列之前生效的为 NULL
	EffectiveAt *time.Time `gorm:"column:effective_at" json:"effective_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	// DeletedAt GORM 软删除字段：删除生效、稳定或编辑中的版本时只置该时间戳；其余版本直接物理删除（见 repo.deleteReleases）。
	// 前端/业务查询（ListByChain/GetByVersion/GetCurrent/ListCurrentByProject 等）自动过滤，
	// 软删除的记录“前端永远查不出来”，但仍在库中、可直接查库查看/恢复。
	DeletedAt gorm.DeletedAt `gorm:"column:deleted_at;index" json:"deleted_at,omitempty"`
}

// TableName 返回表名。
func (RootChainReleaseModel) TableName() string {
	return "wf_root_chain_releases"
}

// ToDef 将数据库模型转换为 RootChainReleaseDef。
func (m *RootChainReleaseModel) ToDef() *workflow.RootChainReleaseDef {
	return &workflow.RootChainReleaseDef{
		Project:               m.Project,
		ChainID:               m.ChainID,
		Version:               m.Version,
		Name:                  m.Name,
		Description:           m.Description,
		DSLJSON:               m.DSLJSON,
		NodeIDs:               m.NodeIDs,
		SubChainIDs:           m.SubChainIDs,
		ConnectionsData:       m.ConnectionsData,
		NodeParamOverrides:    m.NodeParamOverrides,
		NodeCollapseOverrides: m.NodeCollapseOverrides,
		RootResponses:         m.RootResponses,
		IsCurrent:             m.IsCurrent,
		IsStable:              m.IsStable,
		StableNote:            m.StableNote,
		IsEditing:             m.IsEditing,
		PublishedAt:           m.PublishedAt,
	}
}

// FromDef 从 RootChainReleaseDef 填充模型字段。
func (m *RootChainReleaseModel) FromDef(def *workflow.RootChainReleaseDef) {
	m.Project = def.Project
	m.ChainID = def.ChainID
	m.Version = def.Version
	m.Name = def.Name
	m.Description = def.Description
	m.DSLJSON = def.DSLJSON
	m.NodeIDs = def.NodeIDs
	m.SubChainIDs = def.SubChainIDs
	m.ConnectionsData = def.ConnectionsData
	m.NodeParamOverrides = def.NodeParamOverrides
	m.NodeCollapseOverrides = def.NodeCollapseOverrides
	m.RootResponses = def.RootResponses
	m.IsCurrent = def.IsCurrent
	m.IsStable = def.IsStable
	m.StableNote = def.StableNote
	m.IsEditing = def.IsEditing
	m.PublishedAt = def.PublishedAt
}
