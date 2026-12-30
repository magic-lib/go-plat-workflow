package workflow

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/magic-lib/go-plat-utils/semverx"
)

// 发布版本号是字符串，最多 3 段：从草稿发布得到主版本（30），编辑某个发布版本再发布得到它的子版本（30.1、30.1.2）。
// 字符串不能直接比大小（"9" > "30"、"30.10" < "30.2"），先后顺序一律用 CompareReleaseVersion。
const maxReleaseSubVersion = 999

// ErrInvalidReleaseVersion 发布版本号不合法（格式、来源版本或重复）。
var ErrInvalidReleaseVersion = errors.New("workflow: invalid release version")

// ErrReleaseLocked 发布版本不能直接修改：当前生效、标记稳定，打开后已被其他人改过；编辑中的版本也不能设为生效或标记稳定。
var ErrReleaseLocked = errors.New("workflow: release locked")

// ParseReleaseVersion 校验并规范化 30、30.1、30.1.2（允许带 v 前缀），每段为不带前导零的正整数，最多 3 段。
func ParseReleaseVersion(s string) (string, error) {
	v := strings.TrimPrefix(strings.TrimSpace(s), "v")
	parts := strings.Split(v, ".")
	if len(parts) > 3 {
		return "", fmt.Errorf("%w: 版本号 %q 最多 3 段，如 30.1.2", ErrInvalidReleaseVersion, s)
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || strconv.Itoa(n) != p || (i > 0 && n > maxReleaseSubVersion) {
			return "", fmt.Errorf("%w: 版本号 %q 格式不对，应为 30、30.1 或 30.1.2，子版本号为 1~%d", ErrInvalidReleaseVersion, s, maxReleaseSubVersion)
		}
	}
	return v, nil
}

// CompareReleaseVersion 按版本先后比较：30 < 30.1 < 30.1.2 < 30.2 < 30.10 < 31，空串最小。
func CompareReleaseVersion(a, b string) int {
	// 两边都已保证能解析，不会返回错误
	c, _ := semverx.Compare(releaseVersionOrZero(a), releaseVersionOrZero(b))
	return c
}

// releaseVersionOrZero 空串或格式不对的版本号按 0 处理，比任何发布版本都小。
func releaseVersionOrZero(v string) string {
	if semverx.IsValid(v) {
		return v
	}
	return "0"
}

// IsMainReleaseVersion 是否为从草稿发布的主版本（30），而不是子版本（30.1）。
func IsMainReleaseVersion(v string) bool {
	return !strings.Contains(v, ".")
}

// NextMainReleaseVersion 从草稿发布时的新版本号：用过的最大主版本加 1（used 含已删除的版本，不复用）。
func NextMainReleaseVersion(used []string) string {
	return strconv.Itoa(lastMainRelease(used) + 1)
}

// LastMainReleaseVersion 用过的最大主版本号，没有发布过时返回空串。
func LastMainReleaseVersion(used []string) string {
	if last := lastMainRelease(used); last > 0 {
		return strconv.Itoa(last)
	}
	return ""
}

func lastMainRelease(used []string) int {
	last := 0
	for _, v := range used {
		if IsMainReleaseVersion(v) {
			n, _ := strconv.Atoi(v) // 格式不对的得到 0，不影响取最大值
			last = max(last, n)
		}
	}
	return last
}

// IsHighestReleaseVersion version 是否为同一上级下用过的最大版本号（used 含已删除的版本）。
// 新版本号取用过的最大值加 1，这一条必须留在库里，否则彻底删除后版本号会被重用。
func IsHighestReleaseVersion(version string, used []string) bool {
	parent := func(v string) string { return v[:strings.LastIndex(v, ".")+1] }
	return !slices.ContainsFunc(used, func(v string) bool {
		return parent(v) == parent(version) && CompareReleaseVersion(v, version) > 0
	})
}

// ReleaseID 发布版本标识，写入节点日志 root_chain_release_id，形如 R000005@3、R000005@30.1。
func ReleaseID(chainID, version string) string {
	return chainID + "@" + version
}

// ParseReleaseID 解析发布版本标识，返回根链 ID 与版本号；空串或格式不对时 ok=false。
func ParseReleaseID(releaseID string) (chainID, version string, ok bool) {
	chainID, v, found := strings.Cut(strings.TrimSpace(releaseID), "@")
	if !found || chainID == "" {
		return "", "", false
	}
	version, err := ParseReleaseVersion(v)
	if err != nil {
		return "", "", false
	}
	return chainID, version, true
}

// releaseVersionParent 编辑 base 后新版本所属的上级：30 → 30，30.1 → 30.1；
// 30.1.2 已是第 3 段，不再往下分，新版本与它同级，上级为 30.1。
func releaseVersionParent(base string) string {
	if strings.Count(base, ".") == 2 {
		return base[:strings.LastIndex(base, ".")]
	}
	return base
}

// NextSubReleaseVersion 编辑 base 后默认的新版本号：同一上级下已用过的最大序号加 1（used 含已删除的版本，不复用）。
func NextSubReleaseVersion(base string, used []string) (string, error) {
	prefix := releaseVersionParent(base) + "."
	last := 0
	for _, v := range used {
		// 30.1.2 对上级 30 来说不是直接下级，"1.2" 解析失败会跳过
		if rest, ok := strings.CutPrefix(v, prefix); ok {
			if n, err := strconv.Atoi(rest); err == nil {
				last = max(last, n)
			}
		}
	}
	if last >= maxReleaseSubVersion {
		return "", fmt.Errorf("%w: v%s 的子版本已达到上限 %d", ErrInvalidReleaseVersion, base, maxReleaseSubVersion)
	}
	return prefix + strconv.Itoa(last+1), nil
}

// CheckSubReleaseVersion 校验手工填写的版本号：必须是编辑 base 后的那一级子版本，且没有被用过（含已删除的版本）。
func CheckSubReleaseVersion(base, version string, used []string) error {
	prefix := releaseVersionParent(base) + "."
	rest, ok := strings.CutPrefix(version, prefix)
	if !ok || strings.Contains(rest, ".") {
		return fmt.Errorf("%w: 编辑 v%s 后的版本号应为 %sN", ErrInvalidReleaseVersion, base, prefix)
	}
	for _, v := range used {
		if v == version {
			return fmt.Errorf("%w: v%s 已经用过（含已删除的版本），请换一个", ErrInvalidReleaseVersion, version)
		}
	}
	return nil
}
