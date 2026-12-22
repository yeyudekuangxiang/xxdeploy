package actions

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"xxdeploy/internal/model"
)

var uploadFile = &Action{
	ID: model.ActionUpload, Name: "上传文件", Title: "上传到服务器", Kind: model.KindRemote,
	Summary: "通过 SSH 把本机文件上传到目标服务器",
	Behavior: []string{
		"执行前：显示文件大小与目标路径，自动创建远程目录",
		"执行：通过 SSH 连接传输，先写入临时文件，完成后再改名，不会留下不完整的文件",
		"执行中：显示上传进度；执行后：显示耗时与速度",
		"产生变量 RemotePackage（服务器上的包文件），「解压到暂存目录」可以直接选择",
		"判断：上传后比对远程文件与本地文件的 SHA-256，不一致视为失败",
	},
	Params: []Param{
		{Key: "local", Label: "本地文件", Type: TPath, Default: "{{PackageFile}}", Required: true, Accept: OutPackage,
			Help: "选择「打包」产生的 PackageFile"},
		{Key: "remote", Label: "远程路径", Type: TPath, Default: "{{RemoteTmpDir}}/package.tar.gz", Required: true, Remote: true, Help: "目标服务器上的完整文件路径"},
		{Key: "mkdir", Label: "自动创建远程目录", Type: TBool, Default: "true"},
		{Key: "verify", Label: "上传后校验", Type: TBool, Default: "true", Help: "比对 SHA-256；目标机没有 sha256sum 时只比对文件大小"},
	},
	Output:  &Output{Name: "RemotePackage", Label: "服务器上的包文件", Kind: OutRemoteFile, Remote: true, Param: "remote"},
	Timeout: 1800,
	plan: func(p *Plan) {
		remote := p.V.Pair("remote")
		if p.V.Bool("mkdir") {
			p.Remote(Sh("mkdir -p %s", P(path.Dir(remote.Real))), "")
		}
		p.Builtin("上传 " + p.V.Masked("local") + " → " + remote.Masked + "（经 SSH 传输）")
		if p.V.Bool("verify") {
			p.Remote(Sh("sha256sum %s", remote), "校验")
		}
	},
	run: runUpload,
}

// progressReader 统计已读字节并定期输出进度。
type progressReader struct {
	r     io.Reader
	total int64
	x     *Env

	mu       sync.Mutex
	n        int64
	lastPct  int64
	lastTime time.Time
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.mu.Lock()
	p.n += int64(n)
	pct := int64(100)
	if p.total > 0 {
		pct = p.n * 100 / p.total
	}
	if pct < 100 && (pct-p.lastPct >= 10 || time.Since(p.lastTime) > 3*time.Second) {
		p.lastPct, p.lastTime = pct, time.Now()
		p.x.Info("已上传 %d%%（%s / %s）", pct, HumanSize(p.n), HumanSize(p.total))
	}
	p.mu.Unlock()
	return n, err
}

func runUpload(x *Env) Result {
	local, remote := x.V.Pair("local"), x.V.Pair("remote")
	fi, err := os.Stat(local.Real)
	if err != nil || fi.IsDir() {
		return Failed("本地文件不存在：%s（请确认打包步骤已成功）", local.Masked)
	}
	x.Info("准备上传 %s（%s）", filepath.Base(local.Real), HumanSize(fi.Size()))
	x.Info("目标：%s上的 %s", x.TargetLabel(), remote.Masked)
	if _, err := x.Conn(); err != nil {
		return Failed("%v", err)
	}
	dir := P(path.Dir(remote.Real))
	if x.V.Bool("mkdir") {
		if r := x.Remote(Sh("mkdir -p %s", dir), RunOpts{Capture: true}); !r.OK() {
			return procFailure("无法创建远程目录 "+dir.Real, r)
		}
	}
	f, err := os.Open(local.Real)
	if err != nil {
		return Failed("打开本地文件失败：%v", err)
	}
	defer f.Close()
	h := sha256.New()
	pr := &progressReader{r: io.TeeReader(f, h), total: fi.Size(), x: x, lastTime: time.Now()}
	part := remote.Real + ".xxdeploy-part"
	x.Info("开始上传……")
	start := time.Now()
	r := x.Remote(Sh("cat > %s && mv -f %s %s", P(part), P(part), remote), RunOpts{Stdin: pr, Capture: true, Quiet: true,
		Note: "通过 SSH 传输文件内容"})
	if !r.OK() {
		x.Remote(Sh("rm -f %s", P(part)), RunOpts{Silent: true})
		return procFailure("上传失败", r)
	}
	if pr.n != fi.Size() {
		return Failed("上传不完整：只发送了 %s / %s", HumanSize(pr.n), HumanSize(fi.Size()))
	}
	dur := time.Since(start)
	speed := float64(fi.Size()) / dur.Seconds()
	x.Info("传输完成：%s，耗时 %s（%s/s）", HumanSize(fi.Size()), HumanDuration(dur), HumanSize(int64(speed)))
	if !x.V.Bool("verify") {
		return Done("上传完成：%s（%s）→ %s", filepath.Base(local.Real), HumanSize(fi.Size()), remote.Masked)
	}
	localSum := hex.EncodeToString(h.Sum(nil))
	if x.Has("sha256sum") {
		v := x.Remote(Sh("sha256sum %s", remote), RunOpts{Capture: true, Quiet: true, Note: "校验"})
		if !v.OK() {
			return procFailure("校验失败：无法读取远程文件", v)
		}
		remoteSum := strings.Fields(v.Text() + " ")[0]
		if remoteSum != localSum {
			return Failed("校验失败：远程文件 SHA-256 为 %s，本地为 %s，文件在传输中损坏，请重试", remoteSum, localSum)
		}
		x.OK("校验通过：远程文件 SHA-256 与本地一致（%s）", localSum[:16]+"…")
		return Done("上传完成：%s（%s）→ %s，SHA-256 校验一致", filepath.Base(local.Real), HumanSize(fi.Size()), remote.Masked)
	}
	v := x.Remote(Sh("wc -c < %s", remote), RunOpts{Capture: true, Quiet: true, Note: "校验大小"})
	size, _ := strconv.ParseInt(strings.TrimSpace(v.Text()), 10, 64)
	if !v.OK() || size != fi.Size() {
		return Failed("校验失败：远程文件大小 %d 字节，本地 %d 字节", size, fi.Size())
	}
	x.Warn("目标机没有 sha256sum 命令，只核对了文件大小（一致）")
	return Done("上传完成：%s（%s）→ %s，大小一致", filepath.Base(local.Real), HumanSize(fi.Size()), remote.Masked)
}
