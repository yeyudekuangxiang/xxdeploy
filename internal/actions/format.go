package actions

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// HumanSize 字节数转为可读大小。
func HumanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// HumanDuration 时长转为可读文本。
func HumanDuration(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1f 秒", d.Seconds())
	case d < time.Hour:
		return fmt.Sprintf("%d 分 %d 秒", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%d 小时 %d 分", int(d.Hours()), int(d.Minutes())%60)
}

// fileEntry 本地目录中的一个条目。
type fileEntry struct {
	Rel  string // 以 / 分隔的相对路径
	Path string
	Info fs.FileInfo
}

// matchKeep 判断相对路径是否命中保留 / 排除规则：
// 规则不含 / 时按文件名匹配，含 / 时按相对路径匹配；匹配到目录时整个目录生效。
func matchKeep(patterns []string, rel string) bool {
	base := path.Base(rel)
	for _, p := range patterns {
		p = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(p), "./"), "/")
		if p == "" {
			continue
		}
		if strings.Contains(p, "/") {
			if ok, _ := path.Match(p, rel); ok {
				return true
			}
			continue
		}
		if ok, _ := path.Match(p, base); ok {
			return true
		}
	}
	return false
}

// scanDir 列出目录下的文件与子目录（按路径排序），exclude 命中的条目及其子目录被跳过。
func scanDir(root string, exclude []string) (files []fileEntry, dirs []fileEntry, excluded []string, total int64, err error) {
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if len(exclude) > 0 && matchKeep(exclude, rel) {
			excluded = append(excluded, rel)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		e := fileEntry{Rel: rel, Path: p, Info: info}
		switch {
		case d.IsDir():
			dirs = append(dirs, e)
		case info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0:
			files = append(files, e)
			if info.Mode().IsRegular() {
				total += info.Size()
			}
		}
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].Rel < files[j].Rel })
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].Rel < dirs[j].Rel })
	return
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// isWithin 判断 p 是否等于 dir 或位于 dir 之下。
func isWithin(p, dir string) bool {
	p, dir = filepath.Clean(p), filepath.Clean(dir)
	if p == dir {
		return true
	}
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..")
}

// unsafeLocalDir 不允许被清空的本地目录：根目录、用户主目录及其上级、只有一级的目录。
func unsafeLocalDir(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "路径无效"
	}
	if abs == filepath.VolumeName(abs)+string(filepath.Separator) || filepath.Dir(abs) == abs {
		return "不能是根目录"
	}
	if home, err := os.UserHomeDir(); err == nil && isWithin(home, abs) {
		return "不能是用户主目录或其上级目录"
	}
	if filepath.Dir(filepath.Dir(abs)) == filepath.Dir(abs) {
		return "不能是一级目录"
	}
	return ""
}

// unsafeRemoteDir 不允许被清空或覆盖的远程目录。
func unsafeRemoteDir(p string) string {
	clean := path.Clean(p)
	switch {
	case !strings.HasPrefix(clean, "/"):
		return "必须是绝对路径"
	case clean == "/":
		return "不能是根目录"
	case strings.Count(clean, "/") == 1:
		return "不能是一级目录（如 /tmp、/var）"
	}
	for _, sys := range []string{"/usr/bin", "/usr/lib", "/usr/sbin", "/etc/systemd", "/var/lib", "/home"} {
		if clean == sys {
			return "不能是系统目录 " + sys
		}
	}
	return ""
}

func plural(n int, unit string) string { return fmt.Sprintf("%d %s", n, unit) }

// listPreview 最多列出 n 项，其余以“等 N 个”结尾。
func listPreview(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, "、")
	}
	return strings.Join(items[:n], "、") + fmt.Sprintf(" 等 %d 个", len(items))
}
