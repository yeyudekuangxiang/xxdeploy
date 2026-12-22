//go:build !windows

package sshx

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// testServer 进程内 SSH 服务器：exec 请求在本机用 sh 执行，支持 signal 与 direct-tcpip。
type testServer struct {
	addr    string
	hostKey ssh.PublicKey
	ln      net.Listener
}

func startServer(t *testing.T, password string, authorized ssh.PublicKey) *testServer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if password != "" && string(pw) == password {
				return nil, nil
			}
			return nil, errors.New("denied")
		},
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if authorized != nil && bytes.Equal(k.Marshal(), authorized.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("denied")
		},
	}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &testServer{addr: ln.Addr().String(), hostKey: signer.PublicKey(), ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn, cfg)
		}
	}()
	return s
}

func (s *testServer) port() int {
	_, p, _ := net.SplitHostPort(s.addr)
	n, _ := strconv.Atoi(p)
	return n
}

func (s *testServer) serve(conn net.Conn, cfg *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		conn.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		switch nc.ChannelType() {
		case "session":
			ch, creqs, err := nc.Accept()
			if err != nil {
				continue
			}
			go handleSession(ch, creqs)
		case "direct-tcpip":
			var p struct {
				Host     string
				Port     uint32
				OrigHost string
				OrigPort uint32
			}
			if err := ssh.Unmarshal(nc.ExtraData(), &p); err != nil {
				nc.Reject(ssh.ConnectionFailed, "bad payload")
				continue
			}
			target, err := net.Dial("tcp", net.JoinHostPort(p.Host, strconv.Itoa(int(p.Port))))
			if err != nil {
				nc.Reject(ssh.ConnectionFailed, err.Error())
				continue
			}
			ch, creqs, err := nc.Accept()
			if err != nil {
				target.Close()
				continue
			}
			go ssh.DiscardRequests(creqs)
			go func() { io.Copy(ch, target); ch.CloseWrite() }()
			go func() { io.Copy(target, ch); target.Close() }()
		default:
			nc.Reject(ssh.UnknownChannelType, "unsupported")
		}
	}
}

func handleSession(ch ssh.Channel, reqs <-chan *ssh.Request) {
	var mu sync.Mutex
	var cmd *exec.Cmd
	for req := range reqs {
		switch req.Type {
		case "exec":
			var p struct{ Command string }
			ssh.Unmarshal(req.Payload, &p)
			req.Reply(true, nil)
			c := exec.Command("sh", "-c", p.Command)
			c.Stdin, c.Stdout, c.Stderr = ch, ch, ch.Stderr()
			c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			mu.Lock()
			startErr := c.Start()
			cmd = c
			mu.Unlock()
			go func() {
				code := 0
				err := startErr
				if err == nil {
					err = c.Wait()
				}
				if err != nil {
					code = 1
					if c.ProcessState != nil {
						code = c.ProcessState.ExitCode()
					}
					if code < 0 {
						code = 143
					}
				}
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(code)}))
				ch.Close()
			}()
		case "signal":
			mu.Lock()
			if cmd != nil && cmd.Process != nil {
				syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			}
			mu.Unlock()
		default:
			if req.WantReply {
				req.Reply(false, nil)
			}
		}
	}
}

func baseConfig(s *testServer) Config {
	return Config{Host: "127.0.0.1", Port: s.port(), User: "deploy", Timeout: 5 * time.Second}
}

func dialTrusted(t *testing.T, s *testServer, auth Auth) *Client {
	t.Helper()
	cfg := baseConfig(s)
	cfg.Auth = auth
	cfg.TrustedKey = AuthorizedKey(s.hostKey)
	c, err := Dial(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestPasswordLoginAndHostKeyTrust(t *testing.T) {
	s := startServer(t, "pa55word", nil)
	cfg := baseConfig(s)
	cfg.Auth = Auth{Type: AuthPassword, Password: "pa55word"}

	// 首次连接：未知主机，返回指纹，不建立连接
	_, err := Dial(context.Background(), cfg)
	var he *HostKeyError
	if !errors.As(err, &he) || !he.Unknown || he.Key == "" || !strings.HasPrefix(he.Fingerprint, "SHA256:") {
		t.Fatalf("expected unknown host key error, got %v", err)
	}
	// 信任后连接成功
	cfg.TrustedKey = he.Key
	c, err := Dial(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fp, _, _ := c.HostKey()
	if fp != he.Fingerprint {
		t.Fatalf("fingerprint %s != %s", fp, he.Fingerprint)
	}
	var out, errb bytes.Buffer
	code, err := c.Run(context.Background(), "echo hi; echo oops >&2; exit 3", RunOptions{Stdout: &out, Stderr: &errb})
	if err != nil || code != 3 || out.String() != "hi\n" || errb.String() != "oops\n" {
		t.Fatalf("run: code=%d err=%v out=%q stderr=%q", code, err, out.String(), errb.String())
	}

	// 密码错误
	cfg.Auth.Password = "wrong"
	if _, err := Dial(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "登录失败") {
		t.Fatalf("expected login failure, got %v", err)
	}
}

func TestHostKeyMismatchAndKnownHosts(t *testing.T) {
	s := startServer(t, "pw", nil)
	other := startServer(t, "pw", nil)

	cfg := baseConfig(s)
	cfg.Auth = Auth{Type: AuthPassword, Password: "pw"}
	cfg.TrustedKey = AuthorizedKey(other.hostKey)
	_, err := Dial(context.Background(), cfg)
	var he *HostKeyError
	if !errors.As(err, &he) || he.Unknown || !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("expected mismatch, got %v", err)
	}

	// 系统 known_hosts 中已有该主机：直接通过
	dir := t.TempDir()
	kh := filepath.Join(dir, "known_hosts")
	line := knownhosts.Line([]string{knownhosts.Normalize(s.addr)}, s.hostKey)
	os.WriteFile(kh, []byte(line+"\n"), 0o600)
	cfg.TrustedKey = ""
	cfg.KnownHosts = []string{kh, filepath.Join(dir, "missing")}
	c, err := Dial(context.Background(), cfg)
	if err != nil {
		t.Fatalf("known_hosts: %v", err)
	}
	c.Close()

	// known_hosts 中记录的是别的密钥：不一致
	line = knownhosts.Line([]string{knownhosts.Normalize(s.addr)}, other.hostKey)
	os.WriteFile(kh, []byte(line+"\n"), 0o600)
	if _, err := Dial(context.Background(), cfg); !errors.As(err, &he) || he.Unknown {
		t.Fatalf("expected known_hosts mismatch, got %v", err)
	}
}

func TestKeyLogin(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	sshPub, _ := ssh.NewPublicKey(pub)
	s := startServer(t, "", sshPub)

	block, err := ssh.MarshalPrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "id_test")
	os.WriteFile(keyFile, pem.EncodeToMemory(block), 0o600)
	c := dialTrusted(t, s, Auth{Type: AuthKey, KeyPath: keyFile})
	if code, err := c.Run(context.Background(), "true", RunOptions{}); err != nil || code != 0 {
		t.Fatalf("run: %d %v", code, err)
	}

	// 粘贴的加密私钥：缺少密码 / 密码正确
	enc, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "test", []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := baseConfig(s)
	cfg.TrustedKey = AuthorizedKey(s.hostKey)
	cfg.Auth = Auth{Type: AuthKey, KeyContent: string(pem.EncodeToMemory(enc))}
	if _, err := Dial(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "私钥已加密") {
		t.Fatalf("expected passphrase error, got %v", err)
	}
	cfg.Auth.Passphrase = "secret"
	c2, err := Dial(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	c2.Close()
}

func TestStdinUploadAndCancel(t *testing.T) {
	s := startServer(t, "pw", nil)
	c := dialTrusted(t, s, Auth{Type: AuthPassword, Password: "pw"})
	dir := t.TempDir()
	dst := filepath.Join(dir, "pkg.bin")
	data := bytes.Repeat([]byte{0, 1, 2, 255, '\n', '\r'}, 200000)
	code, err := c.Run(context.Background(), "cat > '"+dst+"'", RunOptions{Stdin: bytes.NewReader(data)})
	if err != nil || code != 0 {
		t.Fatalf("upload: %d %v", code, err)
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, data) {
		t.Fatalf("uploaded %d bytes, want %d", len(got), len(data))
	}

	pidFile := filepath.Join(dir, "pid")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	start := time.Now()
	_, err = c.Run(ctx, "echo $$ > '"+pidFile+"'; exec sleep 30", RunOptions{})
	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Fatalf("cancel: err=%v after %v", err, time.Since(start))
	}
	b, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	for i := 0; i < 50 && pid > 0 && syscall.Kill(pid, 0) == nil; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if pid > 0 && syscall.Kill(pid, 0) == nil {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("remote process survived cancel")
	}
}

func TestHTTPOverTunnel(t *testing.T) {
	s := startServer(t, "pw", nil)
	c := dialTrusted(t, s, Auth{Type: AuthPassword, Password: "pw"})
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "ok")
	}))
	defer hs.Close()
	resp, err := c.HTTPClient(3 * time.Second).Get(hs.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ok" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	// 没有程序监听的端口
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	if _, err := c.HTTPClient(2 * time.Second).Get("http://" + addr + "/"); err == nil {
		t.Fatal("expected connection error")
	}
}

func TestDialErrors(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	_, p, _ := net.SplitHostPort(ln.Addr().String())
	ln.Close()
	port, _ := strconv.Atoi(p)
	_, err := Dial(context.Background(), Config{Host: "127.0.0.1", Port: port, User: "x", Auth: Auth{Type: AuthPassword, Password: "x"}, Timeout: 2 * time.Second})
	if err == nil || !strings.Contains(err.Error(), "被拒绝") {
		t.Fatalf("expected refused, got %v", err)
	}
	if _, err := Dial(context.Background(), Config{Host: "127.0.0.1", Port: port, Auth: Auth{Type: AuthPassword}}); err == nil || !strings.Contains(err.Error(), "未设置登录密码") {
		t.Fatalf("expected missing password, got %v", err)
	}
}
