// Package sshx 内置 SSH 客户端：密码 / 私钥 / ssh-agent 登录，严格校验主机密钥，
// 执行远程命令、通过标准输入上传文件、经 SSH 隧道发起 HTTP 请求。
package sshx

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// 登录方式（与 model.Auth* 一致）。
const (
	AuthPassword = "password"
	AuthKey      = "key"
	AuthAgent    = "agent"
)

// Auth 登录凭据。
type Auth struct {
	Type       string
	Password   string
	KeyPath    string
	KeyContent string
	Passphrase string
}

// Config 连接配置。
type Config struct {
	Host string
	Port int
	User string
	Auth Auth
	// TrustedKey 服务器配置中已信任的主机公钥（authorized_keys 格式），优先于 known_hosts。
	TrustedKey string
	// KnownHosts 用于校验主机密钥的 known_hosts 文件（不存在的文件会被忽略，只读不写）。
	KnownHosts []string
	Timeout    time.Duration
}

// HostKeyError 主机密钥未确认或与已信任的不一致。
type HostKeyError struct {
	Unknown     bool   // true：首次连接；false：与已信任的密钥不一致
	Fingerprint string // 服务器出示的密钥指纹
	KeyType     string
	Key         string // 服务器出示的公钥（authorized_keys 格式），确认后可用于“信任”
	Expected    string // 不一致时：已信任密钥的指纹
	Source      string // 不一致时：已信任密钥的来源
}

func (e *HostKeyError) Error() string {
	if e.Unknown {
		return fmt.Sprintf("首次连接该服务器，主机指纹尚未确认（%s %s）。请在「服务器」页面测试连接，核对指纹后点击信任", e.KeyType, e.Fingerprint)
	}
	return fmt.Sprintf("主机密钥与已信任的不一致：服务器出示 %s，已信任 %s（来自%s）。可能是服务器重装或存在中间人攻击，请先与管理员核实", e.Fingerprint, e.Expected, e.Source)
}

// DefaultKnownHosts 系统默认的 known_hosts 文件。
func DefaultKnownHosts() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return []string{filepath.Join(home, ".ssh", "known_hosts")}
}

// ExpandHome 展开 ~ 开头的路径。
func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

// AuthorizedKey 公钥的 authorized_keys 格式。
func AuthorizedKey(k ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

// ParseTrustedKey 解析 authorized_keys 格式的主机公钥，返回指纹。
func ParseTrustedKey(s string) (fingerprint string, err error) {
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(s)))
	if err != nil {
		return "", errors.New("主机公钥格式不正确")
	}
	return ssh.FingerprintSHA256(k), nil
}

// ---------- 认证 ----------

func parseKey(data []byte, passphrase string) (ssh.Signer, error) {
	s, err := ssh.ParsePrivateKey(data)
	if err == nil {
		return s, nil
	}
	var pm *ssh.PassphraseMissingError
	if errors.As(err, &pm) {
		if passphrase == "" {
			return nil, errors.New("私钥已加密，请填写私钥密码")
		}
		s, err = ssh.ParsePrivateKeyWithPassphrase(data, []byte(passphrase))
		if err != nil {
			return nil, errors.New("私钥密码不正确")
		}
		return s, nil
	}
	return nil, fmt.Errorf("无法解析私钥（支持 OpenSSH / PEM 格式）：%v", err)
}

func dialAgent() (io.ReadWriteCloser, error) {
	if runtime.GOOS == "windows" {
		return os.OpenFile(`\\.\pipe\openssh-ssh-agent`, os.O_RDWR, 0)
	}
	sock := os.Getenv("SSH_AUTH_SOCK")
	if sock == "" {
		return nil, errors.New("SSH_AUTH_SOCK 未设置")
	}
	return net.DialTimeout("unix", sock, 3*time.Second)
}

func authMethods(a Auth) ([]ssh.AuthMethod, func(), error) {
	switch a.Type {
	case AuthPassword:
		if a.Password == "" {
			return nil, nil, errors.New("未设置登录密码")
		}
		pw := a.Password
		return []ssh.AuthMethod{
			ssh.Password(pw),
			// 很多服务器通过 PAM 以 keyboard-interactive 方式询问密码。
			ssh.RetryableAuthMethod(ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range questions {
					answers[i] = pw
				}
				return answers, nil
			}), 1),
		}, nil, nil
	case AuthKey:
		var data []byte
		if strings.TrimSpace(a.KeyContent) != "" {
			data = []byte(a.KeyContent)
		} else {
			path := ExpandHome(strings.TrimSpace(a.KeyPath))
			if path == "" {
				return nil, nil, errors.New("未设置私钥文件路径或私钥内容")
			}
			var err error
			if data, err = os.ReadFile(path); err != nil {
				return nil, nil, fmt.Errorf("读取私钥文件 %s 失败：%v", path, err)
			}
		}
		signer, err := parseKey(data, a.Passphrase)
		if err != nil {
			return nil, nil, err
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil, nil
	case AuthAgent, "":
		var signers []ssh.Signer
		var cleanup func()
		if conn, err := dialAgent(); err == nil {
			if s, err := agent.NewClient(conn).Signers(); err == nil {
				signers = append(signers, s...)
			}
			cleanup = func() { conn.Close() }
		}
		if home, err := os.UserHomeDir(); err == nil {
			for _, name := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
				data, err := os.ReadFile(filepath.Join(home, ".ssh", name))
				if err != nil {
					continue
				}
				if s, err := ssh.ParsePrivateKey(data); err == nil { // 加密的默认密钥需通过 ssh-agent 使用
					signers = append(signers, s)
				}
			}
		}
		if len(signers) == 0 {
			if cleanup != nil {
				cleanup()
			}
			return nil, nil, errors.New("没有可用的本机密钥：ssh-agent 未运行或未加载密钥，~/.ssh 下也没有未加密的 id_ed25519 / id_ecdsa / id_rsa")
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signers...)}, cleanup, nil
	default:
		return nil, nil, fmt.Errorf("不支持的登录方式 %q", a.Type)
	}
}

// ---------- 主机密钥 ----------

var probeKey ssh.PublicKey

func init() {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	probeKey, _ = ssh.NewPublicKey(pub)
}

func algorithmsFor(keyType string) []string {
	if keyType == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
	}
	return []string{keyType}
}

// 首次连接时优先协商的主机密钥算法（与 OpenSSH 默认顺序接近）。
var preferredAlgos = []string{
	ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA,
}

func existingFiles(files []string) []string {
	var out []string
	for _, f := range files {
		f = ExpandHome(strings.TrimSpace(f))
		if f == "" {
			continue
		}
		if fi, err := os.Stat(f); err == nil && !fi.IsDir() {
			out = append(out, f)
		}
	}
	return out
}

func hostKeyPolicy(c Config, addr string) (ssh.HostKeyCallback, []string, error) {
	if strings.TrimSpace(c.TrustedKey) != "" {
		trusted, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(c.TrustedKey)))
		if err != nil {
			return nil, nil, errors.New("服务器配置中保存的主机公钥格式不正确，请重新测试连接并信任")
		}
		cb := func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if bytes.Equal(key.Marshal(), trusted.Marshal()) {
				return nil
			}
			return &HostKeyError{Fingerprint: ssh.FingerprintSHA256(key), KeyType: key.Type(), Key: AuthorizedKey(key),
				Expected: ssh.FingerprintSHA256(trusted), Source: "服务器配置"}
		}
		return cb, algorithmsFor(trusted.Type()), nil
	}
	var kh ssh.HostKeyCallback
	if files := existingFiles(c.KnownHosts); len(files) > 0 {
		if cb, err := knownhosts.New(files...); err == nil {
			kh = cb
		}
	}
	var algos []string
	if kh != nil {
		// 用一个不可能存在的密钥探测 known_hosts 中该主机已记录的密钥类型，
		// 协商时只使用这些类型，避免因类型不同被误判为“不一致”。
		// 远端地址用 TEST-NET（RFC 5737），只按主机名匹配。
		err := kh(addr, &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: c.Port}, probeKey)
		var ke *knownhosts.KeyError
		if errors.As(err, &ke) {
			for _, w := range ke.Want {
				algos = append(algos, algorithmsFor(w.Key.Type())...)
			}
		}
	}
	if len(algos) == 0 {
		algos = preferredAlgos
	}
	cb := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		if kh != nil {
			err := kh(hostname, remote, key)
			if err == nil {
				return nil
			}
			var ke *knownhosts.KeyError
			if errors.As(err, &ke) && len(ke.Want) > 0 {
				w := ke.Want[0]
				return &HostKeyError{Fingerprint: ssh.FingerprintSHA256(key), KeyType: key.Type(), Key: AuthorizedKey(key),
					Expected: ssh.FingerprintSHA256(w.Key), Source: fmt.Sprintf(" %s 第 %d 行", w.Filename, w.Line)}
			}
			var re *knownhosts.RevokedError
			if errors.As(err, &re) {
				return &HostKeyError{Fingerprint: ssh.FingerprintSHA256(key), KeyType: key.Type(), Key: AuthorizedKey(key),
					Expected: "（该密钥已被吊销）", Source: " known_hosts"}
			}
		}
		return &HostKeyError{Unknown: true, Fingerprint: ssh.FingerprintSHA256(key), KeyType: key.Type(), Key: AuthorizedKey(key)}
	}
	return cb, dedupe(algos), nil
}

func dedupe(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range list {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// ---------- 连接 ----------

// Client 一个 SSH 连接。
type Client struct {
	c       *ssh.Client
	hostKey ssh.PublicKey
	addr    string

	closeOnce sync.Once
	closed    chan struct{}
	mu        sync.Mutex
	lost      string
}

func describeDialErr(err error, addr string) error {
	msg := err.Error()
	var ne net.Error
	switch {
	case strings.Contains(msg, "connection refused"):
		return fmt.Errorf("连接 %s 被拒绝：端口错误或 sshd 未运行", addr)
	case strings.Contains(msg, "no such host"):
		return fmt.Errorf("无法解析主机名 %s：请检查地址或 VPN / DNS", addr)
	case strings.Contains(msg, "network is unreachable"), strings.Contains(msg, "no route to host"):
		return fmt.Errorf("网络不可达（%s）：请确认 VPN 已连通", addr)
	case errors.As(err, &ne) && ne.Timeout():
		return fmt.Errorf("连接 %s 超时：请确认 VPN 已连通、地址和端口正确", addr)
	}
	return fmt.Errorf("连接 %s 失败：%v", addr, err)
}

func describeHandshakeErr(err error) error {
	var he *HostKeyError
	if errors.As(err, &he) {
		return he
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "unable to authenticate"):
		detail := ""
		if i := strings.Index(msg, "attempted methods"); i >= 0 {
			detail = "（" + strings.TrimSpace(msg[i:]) + "）"
		}
		return errors.New("登录失败：用户名、密码或密钥不正确，或服务器不允许该登录方式" + detail)
	case strings.Contains(msg, "no common algorithm for host key"):
		return errors.New("服务器的主机密钥类型与已信任的不一致（服务器可能已重装）。请在「服务器」页面重新测试连接并核对指纹")
	case strings.Contains(msg, "i/o timeout"), strings.Contains(msg, "deadline exceeded"):
		return errors.New("SSH 握手超时：服务器没有响应")
	case strings.Contains(msg, "EOF"), strings.Contains(msg, "connection reset"):
		return fmt.Errorf("SSH 握手时连接被服务器断开（可能被防火墙或 sshd 的 MaxStartups 限制）：%v", err)
	}
	return fmt.Errorf("SSH 握手失败：%v", err)
}

// Dial 建立连接（含认证与主机密钥校验）。
func Dial(ctx context.Context, c Config) (*Client, error) {
	if c.Port == 0 {
		c.Port = 22
	}
	if c.Timeout <= 0 {
		c.Timeout = 10 * time.Second
	}
	if c.User == "" {
		if u, err := user.Current(); err == nil {
			c.User = u.Username
		}
	}
	addr := net.JoinHostPort(strings.Trim(c.Host, "[]"), strconv.Itoa(c.Port))
	auths, cleanup, err := authMethods(c.Auth)
	if err != nil {
		return nil, err
	}
	if cleanup != nil {
		defer cleanup()
	}
	cb, algos, err := hostKeyPolicy(c, addr)
	if err != nil {
		return nil, err
	}
	var hostKey ssh.PublicKey
	cfg := &ssh.ClientConfig{
		User: c.User,
		Auth: auths,
		HostKeyCallback: func(h string, r net.Addr, k ssh.PublicKey) error {
			err := cb(h, r, k)
			if err == nil {
				hostKey = k
			}
			return err
		},
		HostKeyAlgorithms: algos,
		Timeout:           c.Timeout,
		ClientVersion:     "SSH-2.0-xxdeploy",
	}
	d := net.Dialer{Timeout: c.Timeout, KeepAlive: 30 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, describeDialErr(err, addr)
	}
	// 握手与认证的总时限；ctx 取消时立即断开。
	_ = conn.SetDeadline(time.Now().Add(c.Timeout + 10*time.Second))
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	sc, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	stop()
	if err != nil {
		conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, describeHandshakeErr(err)
	}
	_ = conn.SetDeadline(time.Time{})
	cl := &Client{c: ssh.NewClient(sc, chans, reqs), hostKey: hostKey, addr: addr, closed: make(chan struct{})}
	go cl.keepalive()
	return cl, nil
}

// HostKey 返回本次连接校验通过的主机公钥信息。
func (c *Client) HostKey() (fingerprint, keyType, authorized string) {
	if c.hostKey == nil {
		return "", "", ""
	}
	return ssh.FingerprintSHA256(c.hostKey), c.hostKey.Type(), AuthorizedKey(c.hostKey)
}

// ServerVersion 服务器的 SSH 版本标识。
func (c *Client) ServerVersion() string { return string(c.c.ServerVersion()) }

// Close 关闭连接。
func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.closed)
		err = c.c.Close()
	})
	return err
}

func (c *Client) setLost(msg string) {
	c.mu.Lock()
	if c.lost == "" {
		c.lost = msg
	}
	c.mu.Unlock()
}

// Lost 连接中断原因（未中断时为空）。
func (c *Client) Lost() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lost
}

// Ping 确认连接仍然可用（复用连接前调用）。
func (c *Client) Ping(timeout time.Duration) error {
	if l := c.Lost(); l != "" {
		return errors.New(l)
	}
	select {
	case <-c.closed:
		return errors.New("SSH 连接已关闭")
	default:
	}
	res := make(chan error, 1)
	go func() {
		_, _, err := c.c.SendRequest("keepalive@openssh.com", true, nil)
		res <- err
	}()
	select {
	case err := <-res:
		return err
	case <-time.After(timeout):
		return errors.New("服务器没有响应")
	}
}

// keepalive 每 15 秒探测一次，连续 3 次无响应则断开，避免网络中断后命令一直挂起。
func (c *Client) keepalive() {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	misses := 0
	for {
		select {
		case <-c.closed:
			return
		case <-t.C:
		}
		res := make(chan error, 1)
		go func() {
			_, _, err := c.c.SendRequest("keepalive@openssh.com", true, nil)
			res <- err
		}()
		select {
		case err := <-res:
			if err != nil {
				c.setLost("SSH 连接已断开")
				return
			}
			misses = 0
		case <-time.After(15 * time.Second):
			misses++
			if misses >= 3 {
				c.setLost("服务器 45 秒无响应，SSH 连接已断开（请检查 VPN / 网络）")
				c.c.Close()
				return
			}
		case <-c.closed:
			return
		}
	}
}

// ---------- 执行命令 ----------

// RunOptions 远程命令的输入输出。
type RunOptions struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

var signalNum = map[ssh.Signal]int{
	ssh.SIGHUP: 1, ssh.SIGINT: 2, ssh.SIGQUIT: 3, ssh.SIGABRT: 6, ssh.SIGKILL: 9, ssh.SIGSEGV: 11, ssh.SIGPIPE: 13, ssh.SIGTERM: 15,
}

// Run 在服务器上执行命令，返回退出码。ctx 取消时向远程进程发送 TERM 并关闭会话。
func (c *Client) Run(ctx context.Context, cmd string, o RunOptions) (int, error) {
	sess, err := c.c.NewSession()
	if err != nil {
		if lost := c.Lost(); lost != "" {
			return -1, errors.New(lost)
		}
		return -1, fmt.Errorf("无法打开 SSH 会话：%v", err)
	}
	defer sess.Close()
	sess.Stdin = o.Stdin
	sess.Stdout = o.Stdout
	sess.Stderr = o.Stderr
	if sess.Stdout == nil {
		sess.Stdout = io.Discard
	}
	if sess.Stderr == nil {
		sess.Stderr = io.Discard
	}
	if err := sess.Start(cmd); err != nil {
		return -1, fmt.Errorf("无法启动远程命令：%v", err)
	}
	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()
	select {
	case err := <-done:
		return c.exitCode(err)
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGTERM)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			sess.Close()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
			}
		}
		return -1, ctx.Err()
	}
}

func (c *Client) exitCode(err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	var ee *ssh.ExitError
	if errors.As(err, &ee) {
		if sig := ssh.Signal(ee.Signal()); sig != "" {
			if n, ok := signalNum[sig]; ok {
				return 128 + n, nil
			}
			return -1, fmt.Errorf("远程进程被信号 %s 终止", sig)
		}
		return ee.ExitStatus(), nil
	}
	var em *ssh.ExitMissingError
	if errors.As(err, &em) {
		if lost := c.Lost(); lost != "" {
			return -1, errors.New(lost + "，远程命令的结果未知")
		}
		return -1, errors.New("连接中断，未收到远程命令的退出码（远程命令可能仍在运行）")
	}
	if lost := c.Lost(); lost != "" {
		return -1, errors.New(lost)
	}
	return -1, err
}

// ---------- HTTP（经 SSH 隧道）----------

// ErrForwardingProhibited 服务器禁止端口转发（AllowTcpForwarding no）。
var ErrForwardingProhibited = errors.New("服务器禁止 SSH 端口转发")

// CheckForward 检查服务器是否允许经 SSH 连接访问 addr（端口没有程序监听不算禁止）。
func (c *Client) CheckForward(ctx context.Context, addr string) error {
	conn, err := c.c.DialContext(ctx, "tcp", addr)
	if err == nil {
		conn.Close()
		return nil
	}
	var oce *ssh.OpenChannelError
	if errors.As(err, &oce) && oce.Reason == ssh.Prohibited {
		return ErrForwardingProhibited
	}
	return nil
}

// HTTPClient 返回一个所有请求都经本连接、从服务器本机发出的 HTTP 客户端。
func (c *Client) HTTPClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := c.c.DialContext(ctx, network, addr)
			if err != nil {
				var oce *ssh.OpenChannelError
				if errors.As(err, &oce) {
					switch oce.Reason {
					case ssh.Prohibited:
						return nil, ErrForwardingProhibited
					case ssh.ConnectionFailed:
						return nil, fmt.Errorf("连接被拒绝（服务器上 %s 没有程序在监听）", addr)
					}
				}
				return nil, err
			}
			return conn, nil
		},
		// 健康检查访问的是服务器本机地址，常为自签名证书，不校验证书。
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: timeout,
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}
