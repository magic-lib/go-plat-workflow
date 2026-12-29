package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// 公共可选值：按项目维护一份可选值列表，Activity 参数用 arguments[].options_ref 引用它的 key（引用多份时用逗号分隔），
// 只存引用不复制内容，改一处所有引用的参数同时生效。

var (
	// ErrOptionSetNotFound 公共可选值不存在
	ErrOptionSetNotFound = errors.New("公共可选值不存在")
	// ErrOptionSetInvalid 公共可选值填写不合规
	ErrOptionSetInvalid = errors.New("公共可选值填写有误")
	// ErrOptionSetReferenced 仍被 Activity 引用，不能删除
	ErrOptionSetReferenced = errors.New("公共可选值仍被引用，不能删除")
	// ErrOptionSetConflict 打开后已被别人修改
	ErrOptionSetConflict = errors.New("公共可选值已被其他人修改，请重新打开后再改")
	// ErrOptionSetValueInUse 去掉的值仍在链里使用，需要用户确认
	ErrOptionSetValueInUse = errors.New("去掉的可选值仍在使用")
)

var optionSetKeyPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

// OptionSetDef 一份公共可选值
type OptionSetDef struct {
	Project string `json:"project"`
	// Key 引用用的标识，同一项目内唯一，创建后不能修改
	Key string `json:"key"`
	// Name 显示名称
	Name string `json:"name"`
	// Remark 备注
	Remark string `json:"remark"`
	// Options 可选值列表
	Options []string `json:"options"`
	// Version 每次修改加 1，保存时用来发现别人已改过
	Version int `json:"version"`
	// UpdatedAt 最后修改时间
	UpdatedAt time.Time `json:"updated_at"`
	// Refs 引用它的 Activity 参数，列表接口实时计算，不入库
	Refs []OptionSetRef `json:"refs"`
}

// OptionSetRef 引用公共可选值的一个 Activity 参数
type OptionSetRef struct {
	ActivityID string `json:"activity_id"`
	Name       string `json:"name"`
	ParamKey   string `json:"param_key"`
}

// Normalize 去掉首尾空格、空白项和重复项，并检查必填和长度。
func (d *OptionSetDef) Normalize() error {
	d.Key, d.Name, d.Remark = strings.TrimSpace(d.Key), strings.TrimSpace(d.Name), strings.TrimSpace(d.Remark)
	d.Options = normalizeOptions(d.Options)
	switch {
	case !optionSetKeyPattern.MatchString(d.Key):
		return fmt.Errorf("%w：key 要以字母开头，只能用字母、数字和下划线，最多 64 个字符", ErrOptionSetInvalid)
	case d.Name == "" || len([]rune(d.Name)) > 128:
		return fmt.Errorf("%w：请填写显示名称，最多 128 个字", ErrOptionSetInvalid)
	case len([]rune(d.Remark)) > 512:
		return fmt.Errorf("%w：备注最多 512 个字", ErrOptionSetInvalid)
	case len(d.Options) == 0:
		return fmt.Errorf("%w：至少填写一个可选值", ErrOptionSetInvalid)
	}
	return nil
}

// ActivityOptionRefs 提取 Activity 参数定义里引用的公共可选值（参数 key -> 公共可选值 key 列表）。
func ActivityOptionRefs(arguments json.RawMessage) map[string][]string {
	out := make(map[string][]string)
	for _, it := range parseActivityOptionItems(arguments) {
		if refs := it.refs(); it.Key != "" && len(refs) > 0 {
			out[it.Key] = refs
		}
	}
	return out
}

// FindNewlyInvalidValues 找出按 oldOptions 可选、按 newOptions 不再可选的固定值，参数含义同 FindParamOptionViolations。
func FindNewlyInvalidValues(instanceIDs []string, overrides map[string]map[string]any, oldOptions, newOptions NodeParamOptions) []ParamOptionViolation {
	var out []ParamOptionViolation
	for _, v := range FindParamOptionViolations(instanceIDs, overrides, newOptions) {
		allowed, _ := oldOptions.allowed(instanceBaseID(v.InstanceID), v.Key, v.GroupKey)
		if containsString(allowed, v.Value) {
			out = append(out, v)
		}
	}
	return out
}
