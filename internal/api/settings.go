package api

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"xxdeploy/internal/model"
	"xxdeploy/internal/render"
)

var (
	credNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	envNameRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func expandHome(p string) string { return render.ExpandHome(strings.TrimSpace(p)) }

func statFile(p string) (os.FileInfo, error) {
	if p == "" {
		return nil, os.ErrNotExist
	}
	return os.Stat(p)
}

// CheckLoopback 校验监听地址只能是回环地址（需求：不监听 0.0.0.0）。
func CheckLoopback(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("监听地址 %q 格式应为 主机:端口，例如 127.0.0.1:5080", addr)
	}
	if !isLoopbackHost(host) {
		return fmt.Errorf("监听地址只能是回环地址（127.0.0.1 / localhost / ::1），当前为 %q", host)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("端口 %q 不合法", port)
	}
	return nil
}

func validateSettings(st *model.Settings) error {
	if err := CheckLoopback(st.ListenAddr); err != nil {
		return err
	}
	if st.SSHConnectTimeout < 1 || st.SSHConnectTimeout > 300 {
		return errors.New("SSH 连接超时应在 1-300 秒之间")
	}
	if st.DefaultTimeoutSec < 1 || st.DefaultTimeoutSec > 7*24*3600 {
		return errors.New("默认步骤超时应在 1 秒到 7 天之间")
	}
	if st.LogDir != "" {
		dir := expandHome(st.LogDir)
		if !filepath.IsAbs(dir) {
			return errors.New("日志目录必须是绝对路径")
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("无法创建日志目录：%v", err)
		}
		st.LogDir = dir
	}
	if st.WorkRoot != "" {
		dir := expandHome(st.WorkRoot)
		if !filepath.IsAbs(dir) {
			return errors.New("工作目录必须是绝对路径")
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("无法创建工作目录：%v", err)
		}
		st.WorkRoot = filepath.Clean(dir)
	}
	if st.KeepWorkDirs != nil && (*st.KeepWorkDirs < 0 || *st.KeepWorkDirs > 1000) {
		return errors.New("保留的执行工作目录数量应在 0-1000 之间（0 表示不自动删除）")
	}
	st.KnownHostsFile = strings.TrimSpace(st.KnownHostsFile)
	st.OperatorName = strings.TrimSpace(st.OperatorName)
	seen := map[string]bool{}
	for i := range st.Credentials {
		c := &st.Credentials[i]
		c.Name = strings.TrimSpace(c.Name)
		c.KeyPath = strings.TrimSpace(c.KeyPath)
		c.EnvVar = strings.TrimSpace(c.EnvVar)
		if !credNameRe.MatchString(c.Name) {
			return fmt.Errorf("凭据名称 %q 不合法（字母、数字、._-）", c.Name)
		}
		if seen[c.Name] {
			return fmt.Errorf("凭据名称 %s 重复", c.Name)
		}
		seen[c.Name] = true
		switch c.Type {
		case model.CredSecret:
			if !envNameRe.MatchString(c.EnvVar) {
				return fmt.Errorf("凭据 %s 的环境变量名 %q 不合法", c.Name, c.EnvVar)
			}
			c.KeyPath = ""
		default:
			return fmt.Errorf("凭据 %s 的类型 %q 不支持", c.Name, c.Type)
		}
	}
	return nil
}
