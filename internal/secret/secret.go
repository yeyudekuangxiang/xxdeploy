// Package secret 用本地密钥（AES-256-GCM）加密保存服务器密码等敏感信息。
//
// 密钥文件位于数据目录（权限 0600），首次使用时生成。数据库被单独拷走时无法解密；
// 备份数据目录时需要连同密钥文件一起备份。
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

const prefix = "v1:"

// ErrDecrypt 无法解密（密钥文件被替换或数据损坏）。
var ErrDecrypt = errors.New("无法解密已保存的敏感信息（密钥文件可能已更换），请重新填写密码或私钥")

// Box 加解密器。
type Box struct {
	aead cipher.AEAD
}

// Open 读取或创建密钥文件。
func Open(path string) (*Box, error) {
	key, err := loadKey(path)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

func loadKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		key, derr := hex.DecodeString(strings.TrimSpace(string(b)))
		if derr != nil || len(key) != 32 {
			return nil, fmt.Errorf("密钥文件 %s 格式不正确", path)
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("读取密钥文件失败: %w", err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	// O_EXCL：并发启动时不会互相覆盖。
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return loadKey(path)
		}
		return nil, fmt.Errorf("创建密钥文件失败: %w", err)
	}
	defer f.Close()
	if _, err := f.WriteString(hex.EncodeToString(key) + "\n"); err != nil {
		return nil, fmt.Errorf("写入密钥文件失败: %w", err)
	}
	return key, nil
}

// Seal 加密；空内容返回空字符串。
func (b *Box) Seal(plain []byte) (string, error) {
	if len(plain) == 0 {
		return "", nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := b.aead.Seal(nonce, nonce, plain, nil)
	return prefix + base64.StdEncoding.EncodeToString(out), nil
}

// Open 解密；空字符串返回空内容。
func (b *Box) Open(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	raw, ok := strings.CutPrefix(s, prefix)
	if !ok {
		return nil, ErrDecrypt
	}
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(data) < b.aead.NonceSize() {
		return nil, ErrDecrypt
	}
	n := b.aead.NonceSize()
	plain, err := b.aead.Open(nil, data[:n], data[n:], nil)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plain, nil
}
