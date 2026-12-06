// Package platformconn 保存门店在美团、点评商家后台上的登录态（ADR-0017，#559）：店主经远程浏览器登录，
// 登录态（Playwright 的 storageState）用部署配置里的密钥加密后按门店存库；运行时按门店取出、装进只读浏览器会话。
package platformconn

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// KeyEnv 是加密密钥的环境变量：32 字节的标准 base64（例如 `openssl rand -base64 32`）。没设置时连接商家后台的功能关闭。
const KeyEnv = "PLATFORM_CONN_KEY"

// sealVersion 是密文的版本前缀：以后换密钥或换算法时，按前缀认出旧密文。
const sealVersion = "v1:"

// Cipher 用 AES-256-GCM 加密登录态；每次加密用新的随机 nonce。
type Cipher struct {
	aead cipher.AEAD
}

// NewCipher 用 32 字节的密钥造一个 Cipher。
func NewCipher(key []byte) (*Cipher, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("密钥要 32 字节，实际 %d 字节", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Cipher{aead: aead}, nil
}

// CipherFromEnv 按环境变量 PLATFORM_CONN_KEY 造 Cipher；没设置返回 nil（功能关闭），设置了但不是 32 字节的 base64 返回错误。
func CipherFromEnv(getenv func(string) string) (*Cipher, error) {
	value := strings.TrimSpace(getenv(KeyEnv))
	if value == "" {
		return nil, nil
	}
	key, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("%s 不是合法的 base64", KeyEnv)
	}
	c, err := NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", KeyEnv, err)
	}
	return c, nil
}

// Seal 加密 plain，返回带版本前缀的文本。aad 是不加密但要校验的附加数据（门店和平台）：密文被挪到别的门店的行里就解不开。
func (c *Cipher) Seal(plain []byte, aad string) (string, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := c.aead.Seal(nonce, nonce, plain, []byte(aad))
	return sealVersion + base64.StdEncoding.EncodeToString(sealed), nil
}

// Open 解开 Seal 的结果；版本不认识、被改过或 aad 不对都返回错误。
func (c *Cipher) Open(sealed, aad string) ([]byte, error) {
	body, ok := strings.CutPrefix(sealed, sealVersion)
	if !ok {
		return nil, errors.New("登录态密文的版本不认识")
	}
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil || len(raw) < c.aead.NonceSize() {
		return nil, errors.New("登录态密文格式不对")
	}
	plain, err := c.aead.Open(nil, raw[:c.aead.NonceSize()], raw[c.aead.NonceSize():], []byte(aad))
	if err != nil {
		return nil, errors.New("登录态解密失败")
	}
	return plain, nil
}
