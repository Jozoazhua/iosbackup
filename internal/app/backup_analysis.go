package app

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

type backupUsage struct {
	largest []backupLargeFile
	Files   int64 `json:"files"`
	Bytes   int64 `json:"bytes"`
	Unknown int64 `json:"unknown,omitempty"`
}

type backupUsageGroup struct {
	Name string `json:"name"`
	backupUsage
}

type backupLargeFile struct {
	Domain string `json:"domain"`
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
}

type backupAnalysis struct {
	backupUsage
	Categories    []backupUsageGroup `json:"categories"`
	Apps          []backupUsageGroup `json:"apps"`
	AppsTruncated bool               `json:"apps_truncated,omitempty"`
	Largest       []backupLargeFile  `json:"largest"`
}

type backupAnalysisBuilder struct {
	result           backupAnalysis
	categories, apps map[string]*backupUsage
}

// 仅用合法 fileID 定位对象，绝不将清单中的设备路径拼到宿主路径。
// 与解包一致，优先分目录布局。-1 表示大小未知，保留真实的零字节文件。
func (src backupIndexSource) backupObjectSize(root *os.Root, id string) (int64, error) {
	if !backupFileIDPattern.MatchString(id) {
		return -1, nil
	}
	id = strings.ToLower(id)
	if size, ok := src.objectSizes[id]; ok {
		return size, nil
	}
	dir, err := root.Lstat(id[:2])
	if err == nil && !dir.IsDir() {
		return -1, errBackupIndexUnsafeSource
	}
	var info os.FileInfo
	if err == nil {
		info, err = root.Lstat(id[:2] + "/" + id)
	}
	if errors.Is(err, os.ErrNotExist) {
		info, err = root.Lstat(id)
	}
	if err != nil {
		return -1, nil
	}
	if !info.Mode().IsRegular() {
		return -1, errBackupIndexUnsafeSource
	}
	return info.Size(), nil
}

func isBackupAppDomain(domain string) bool {
	return strings.HasPrefix(domain, "AppDomain-") || strings.HasPrefix(domain, "AppDomainGroup-") || strings.HasPrefix(domain, "AppDomainPlugin-")
}

func backupCategory(domain, name string, app bool) string {
	p := strings.ToLower(name)
	if domain == "HomeDomain" || domain == "MediaDomain" || domain == "WirelessDomain" {
		switch {
		case strings.HasPrefix(p, "library/sms/"), strings.HasPrefix(p, "library/messages/"):
			return "messages"
		case strings.HasPrefix(p, "library/addressbook/"):
			return "contacts"
		case strings.HasPrefix(p, "library/callhistory"), strings.HasPrefix(p, "library/call_history/"):
			return "calls"
		case strings.HasPrefix(p, "library/notes/"):
			return "notes"
		case strings.HasPrefix(p, "library/calendar/"):
			return "calendar"
		case strings.HasPrefix(p, "library/safari/"):
			return "safari"
		}
	}
	if domain == "AppDomainGroup-group.com.apple.notes" || domain == "AppDomain-com.apple.mobilenotes" {
		return "notes"
	}
	switch path.Ext(p) {
	case ".jpg", ".jpeg", ".png", ".gif", ".heic", ".heif", ".webp", ".tif", ".tiff", ".dng", ".avif":
		return "photos"
	case ".mov", ".mp4", ".m4v", ".avi", ".mkv", ".webm", ".3gp":
		return "videos"
	case ".aac", ".mp3", ".m4a", ".wav", ".flac", ".caf", ".aiff":
		return "audio"
	case ".pdf", ".txt", ".rtf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".pages", ".numbers", ".key", ".epub", ".csv":
		return "documents"
	}
	if app {
		return "appData"
	}
	return "other"
}

func (u *backupUsage) add(size int64) {
	u.Files++
	if size < 0 {
		u.Unknown++
	} else {
		u.Bytes += size
	}
}

func addBackupGroup(groups map[string]*backupUsage, name string, file backupLargeFile, limit int) {
	if groups[name] == nil {
		groups[name] = &backupUsage{}
	}
	u := groups[name]
	u.add(file.Bytes)
	u.largest = rankBackupFile(u.largest, file, limit)
}

func (a *backupAnalysisBuilder) add(r backupIndexRecord, size int64) error {
	if _, err := checkedBackupIndexSize(a.result.Bytes, max(size, 0)); err != nil {
		return err
	}
	if a.categories == nil {
		a.categories = make(map[string]*backupUsage)
		a.apps = make(map[string]*backupUsage)
	}
	app := isBackupAppDomain(r.Domain)
	a.result.add(size)
	file := backupLargeFile{analysisLabel(r.Domain, 300), analysisLabel(r.RelativePath, 1024), size}
	addBackupGroup(a.categories, backupCategory(r.Domain, r.RelativePath, app), file, 10)
	if app {
		// 限制异常清单的内存占用。共享容器和扩展各自统计，避免猜测所属 App。
		if len(r.Domain) > 300 || (len(a.apps) >= 4096 && a.apps[r.Domain] == nil) {
			a.result.AppsTruncated = true
		} else {
			addBackupGroup(a.apps, r.Domain, file, 5)
		}
	}
	file.Domain = analysisLabel(r.Domain, 192)
	file.Path = analysisLabel(r.RelativePath, 384)
	a.result.Largest = rankBackupFile(a.result.Largest, file, 10)
	return nil
}

func rankBackupFile(files []backupLargeFile, file backupLargeFile, limit int) []backupLargeFile {
	if file.Bytes <= 0 || (len(files) == limit && files[limit-1].Bytes >= file.Bytes) {
		return files
	}
	i := len(files)
	for i > 0 && files[i-1].Bytes < file.Bytes {
		i--
	}
	return slices.Insert(files, i, file)[:min(len(files)+1, limit)]
}

// 每组的路径仅随当前来源在内存中保留，不扩充持久化索引。
type backupGroupDetail struct {
	DisplayName string            `json:"display_name,omitempty"`
	Files       []backupLargeFile `json:"files"`
}

func (a *backupAnalysis) groups(names map[string]string) map[string]backupGroupDetail {
	if a == nil {
		return nil
	}
	out := make(map[string]backupGroupDetail, len(a.Categories)+len(a.Apps))
	for _, g := range a.Categories {
		out[g.Name] = backupGroupDetail{Files: g.largest}
	}
	for _, g := range a.Apps {
		item := backupGroupDetail{Files: g.largest}
		if id, ok := strings.CutPrefix(g.Name, "AppDomain-"); ok {
			item.DisplayName = names[id]
		}
		out[g.Name] = item
	}
	return out
}

func analysisLabel(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	s = s[len(s)-limit:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return "…" + s
}

func sortedBackupGroups(groups map[string]*backupUsage) []backupUsageGroup {
	rows := make([]backupUsageGroup, 0, len(groups))
	for name, u := range groups {
		rows = append(rows, backupUsageGroup{name, *u})
	}
	slices.SortFunc(rows, func(a, b backupUsageGroup) int {
		if a.Bytes != b.Bytes {
			return cmp.Compare(b.Bytes, a.Bytes)
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return rows
}

func (a *backupAnalysisBuilder) finish() *backupAnalysis {
	s := &a.result
	s.Categories = sortedBackupGroups(a.categories)
	s.Apps = sortedBackupGroups(a.apps)
	// current.json 上限 128 KiB，给概况、分类及转义后的大文件路径留出空间。
	left := 72 << 10
	for i, row := range s.Apps {
		b, _ := json.Marshal(row)
		left -= len(b) + 1
		if left < 0 {
			s.Apps = s.Apps[:i]
			s.AppsTruncated = true
			break
		}
	}
	return s
}
