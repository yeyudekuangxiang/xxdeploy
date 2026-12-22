package actions

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"xxdeploy/internal/model"
)

var packageTarGz = &Action{
	ID: "package.targz", Name: "打包为 tar.gz", Title: "打包", Kind: model.KindLocal,
	Summary: "把发布目录打包成 tar.gz 文件（内置实现，不依赖本机 tar 命令）",
	Behavior: []string{
		"执行前：统计打包目录的文件数与大小，显示排除的文件",
		"执行：逐个添加文件并显示，保留目录结构与可执行权限",
		"执行后：显示包文件路径、大小、压缩率与 SHA-256 校验值",
		"产生变量 PackageFile（包文件），「上传文件」可以直接选择",
		"判断：打包目录不存在或为空时失败",
	},
	Params: []Param{
		{Key: "source", Label: "打包目录", Type: TPath, Default: "{{PublishDir}}", Required: true, Accept: OutPublish,
			Help: "选择「dotnet 发布」产生的 PublishDir"},
		{Key: "exclude", Label: "排除文件", Type: TTextarea, Placeholder: "每行一个，如：\n*.pdb\nappsettings.Development.json",
			Help: "不打进包里的文件。不含 / 时按文件名匹配，含 / 时按相对路径匹配，支持 * 和 ?"},
		{Key: "output", Label: "包文件", Type: TPath, Advanced: true, Placeholder: "留空自动放在本次执行的工作目录下",
			Help: "一般不用填写；指定时为 .tar.gz 文件的完整路径，目录不存在时自动创建"},
	},
	Output:  &Output{Name: "PackageFile", Label: "包文件", Kind: OutPackage, Param: "output", Path: "package.tar.gz", Ext: ".tar.gz"},
	Timeout: 600,
	check: func(c *Check) {
		src, out := c.V.Get("source"), c.V.Get("output")
		if src != "" && out != "" && isWithin(out, src) {
			c.Error("params.output", "的包文件不能放在打包目录里面")
		}
	},
	plan: func(p *Plan) {
		desc := fmt.Sprintf("打包 %s → %s", p.V.Masked("source"), p.V.Masked("output"))
		if ex := p.V.Lines("exclude"); len(ex) > 0 {
			desc += "（排除 " + strings.Join(ex, "、") + "）"
		}
		p.Builtin(desc)
	},
	run: runPackage,
}

func runPackage(x *Env) Result {
	src, out := x.V.Pair("source"), x.V.Pair("output")
	exclude := x.V.Lines("exclude")
	x.Info("准备打包目录：%s", src.Masked)
	if !isDir(src.Real) {
		return Failed("打包目录不存在：%s（请确认上一步发布成功）", src.Masked)
	}
	if isWithin(out.Real, src.Real) {
		return Failed("包文件不能放在打包目录里面")
	}
	files, dirs, excluded, total, err := scanDir(src.Real, exclude)
	if err != nil {
		return Failed("读取打包目录失败：%v", err)
	}
	if len(files) == 0 {
		return Failed("打包目录 %s 中没有文件", src.Masked)
	}
	x.Info("共 %d 个文件，合计 %s", len(files), HumanSize(total))
	if len(excluded) > 0 {
		x.Info("按规则排除 %d 项：%s", len(excluded), listPreview(excluded, 8))
	}
	if err := os.MkdirAll(filepath.Dir(out.Real), 0o755); err != nil {
		return Failed("创建包文件目录失败：%v", err)
	}
	tmp := out.Real + ".part"
	x.Info("开始打包 → %s", out.Masked)
	if err := writeTarGz(x, tmp, dirs, files); err != nil {
		os.Remove(tmp)
		if x.Cancelled() {
			return Failed("打包已取消")
		}
		return Failed("打包失败：%v", err)
	}
	if err := os.Rename(tmp, out.Real); err != nil {
		os.Remove(tmp)
		return Failed("保存包文件失败：%v", err)
	}
	fi, err := os.Stat(out.Real)
	if err != nil {
		return Failed("读取包文件失败：%v", err)
	}
	sum, err := fileSHA256(out.Real)
	if err != nil {
		return Failed("计算校验值失败：%v", err)
	}
	x.Info("包文件：%s", out.Masked)
	if total > 0 && fi.Size() < total {
		x.Info("包大小 %s（原始 %s，压缩到 %d%%），共 %d 个文件", HumanSize(fi.Size()), HumanSize(total), fi.Size()*100/total, len(files))
	} else {
		x.Info("包大小 %s（原始 %s），共 %d 个文件", HumanSize(fi.Size()), HumanSize(total), len(files))
	}
	x.Info("SHA-256：%s", sum)
	return Done("打包完成：%s（%s，%d 个文件）", filepath.Base(out.Real), HumanSize(fi.Size()), len(files))
}

func writeTarGz(x *Env, path string, dirs, files []fileEntry) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, _ := gzip.NewWriterLevel(f, gzip.BestCompression)
	tw := tar.NewWriter(gz)
	for _, d := range dirs {
		hdr := &tar.Header{Typeflag: tar.TypeDir, Name: d.Rel + "/", Mode: 0o755, ModTime: d.Info.ModTime()}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
	}
	for _, e := range files {
		if x.Cancelled() {
			return x.Ctx.Err()
		}
		if e.Info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(e.Path)
			if err != nil {
				return err
			}
			hdr := &tar.Header{Typeflag: tar.TypeSymlink, Name: e.Rel, Linkname: target, Mode: 0o777, ModTime: e.Info.ModTime()}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			x.Out("  添加 %s → %s（链接）", e.Rel, target)
			continue
		}
		mode := int64(0o644)
		if runtime.GOOS != "windows" && e.Info.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: e.Rel, Size: e.Info.Size(), Mode: mode, ModTime: e.Info.ModTime()}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		src, err := os.Open(e.Path)
		if err != nil {
			return err
		}
		n, err := io.Copy(tw, src)
		src.Close()
		if err != nil {
			return err
		}
		if n != e.Info.Size() {
			return fmt.Errorf("文件 %s 在打包过程中发生变化", e.Rel)
		}
		x.Out("  添加 %s（%s）", e.Rel, HumanSize(n))
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return f.Sync()
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
