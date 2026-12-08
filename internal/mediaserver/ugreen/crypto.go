// Package ugreen 实现 MoviePilot V2 兼容的绿联影视（UGREEN NAS）统一加密通道客户端。
package ugreen

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// Crypto 严格对齐 V2 `app/modules/ugreen/crypto.py`：
// RSA PKCS1v15 分段加密 + AES-256-GCM (12字节 IV || ciphertext || tag) + X-Ugreen-* 安全头。
type Crypto struct {
	pubKey        *rsa.PublicKey
	pubKeyPEM     string
	token         string
	clientID      string
	clientVersion string
	ugAgent       string
	language      string
}

// NewCrypto 从 PEM 或裸 Base64 公钥构造绿联加密器。
func NewCrypto(rawPublicKey, token, clientID, clientVersion, ugAgent, language string) (*Crypto, error) {
	pemText := normalizePublicKeyPEM(rawPublicKey)
	pub, err := parseRSAPublicKey(pemText)
	if err != nil {
		return nil, err
	}
	if clientVersion == "" {
		clientVersion = "76363"
	}
	if ugAgent == "" {
		ugAgent = "PC/WEB"
	}
	if language == "" {
		language = "zh-CN"
	}
	return &Crypto{
		pubKey:        pub,
		pubKeyPEM:     pemText,
		token:         token,
		clientID:      clientID,
		clientVersion: clientVersion,
		ugAgent:       ugAgent,
		language:      language,
	}, nil
}

func normalizePublicKeyPEM(raw string) string {
	key := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), `"`))
	key = strings.ReplaceAll(key, `\n`, "\n")
	if strings.Contains(key, "BEGIN") {
		if !strings.HasSuffix(key, "\n") {
			key += "\n"
		}
		return key
	}
	return "-----BEGIN RSA PUBLIC KEY-----\n" + key + "\n-----END RSA PUBLIC KEY-----\n"
}

func decodeMaybeBase64PublicKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.Contains(raw, "BEGIN") {
		return raw
	}
	if decoded, err := base64.StdEncoding.DecodeString(raw); err == nil && strings.Contains(string(decoded), "BEGIN") {
		return string(decoded)
	}
	return raw
}

func parseRSAPublicKey(pemText string) (*rsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, errors.New("绿联 RSA 公钥格式无效")
	}
	if pub, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
		if rsaPub, ok := pub.(*rsa.PublicKey); ok {
			return rsaPub, nil
		}
	}
	if rsaPub, err := x509.ParsePKCS1PublicKey(block.Bytes); err == nil {
		return rsaPub, nil
	}
	return nil, errors.New("无法解析绿联 RSA 公钥")
}

// GenerateAESKey 生成 32 字符 hex 作为 AES-256 密钥（对齐 V2 `uuid.uuid4().hex`）。
func GenerateAESKey() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// RSAEncryptLong 按 PKCS1v15 分段加密长字符串并输出 Base64。
func (c *Crypto) RSAEncryptLong(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	maxChunk := c.pubKey.Size() - 11
	if maxChunk <= 0 {
		return "", errors.New("RSA 密钥长度过短")
	}
	raw := []byte(plaintext)
	var out []byte
	for start := 0; start < len(raw); start += maxChunk {
		end := start + maxChunk
		if end > len(raw) {
			end = len(raw)
		}
		enc, err := rsa.EncryptPKCS1v15(rand.Reader, c.pubKey, raw[start:end])
		if err != nil {
			return "", err
		}
		out = append(out, enc...)
	}
	return base64.StdEncoding.EncodeToString(out), nil
}

// AESGCMEncrypt 使用 32 字节 UTF-8 AES 密钥与随机 12 字节 IV 加密并输出 Base64。
func AESGCMEncrypt(plaintext, aesKey string) (string, error) {
	block, err := aes.NewCipher([]byte(aesKey))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	iv := make([]byte, 12)
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	ct := gcm.Seal(nil, iv, []byte(plaintext), nil)
	combined := append(iv, ct...)
	return base64.StdEncoding.EncodeToString(combined), nil
}

// AESGCMDecrypt 解密绿联 AES-GCM Base64 密文（前 12 字节为 IV）。
func AESGCMDecrypt(payloadB64, aesKey string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(payloadB64))
	if err != nil || len(raw) < 12+16 {
		return "", errors.New("绿联密文无效")
	}
	block, err := aes.NewCipher([]byte(aesKey))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	plain, err := gcm.Open(nil, raw[:12], raw[12:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// BuildSecurityKey 返回 MD5(token) hex。
func BuildSecurityKey(token string) string {
	sum := md5.Sum([]byte(token))
	return hex.EncodeToString(sum[:])
}

// EncryptBody 返回 `{encrypt_req_body, req_body_sha256}`。
func EncryptBody(data any, aesKey string) (map[string]string, error) {
	encoded, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	enc, err := AESGCMEncrypt(string(encoded), aesKey)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(encoded)
	return map[string]string{
		"encrypt_req_body": enc,
		"req_body_sha256":  hex.EncodeToString(hash[:]),
	}, nil
}

// EncodeQuery 按确定顺序把明文查询参数序列化为 query string。
func EncodeQuery(params map[string]any) string {
	if len(params) == 0 {
		return ""
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v := params[k]
		if v == nil {
			parts = append(parts, url.QueryEscape(k)+"=")
			continue
		}
		parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(fmt.Sprint(v)))
	}
	return strings.Join(parts, "&")
}

// BuildHeaders 生成带 `X-Ugreen-Security-Key/Code` 与 `X-Ugreen-Token` 的加密头。
func (c *Crypto) BuildHeaders(aesKey string) (map[string]string, error) {
	headers := map[string]string{
		"Accept":             "application/json, text/plain, */*",
		"Client-Id":          c.clientID,
		"Client-Version":     c.clientVersion,
		"UG-Agent":           c.ugAgent,
		"X-Specify-Language": c.language,
	}
	if c.token != "" {
		secCode, err := c.RSAEncryptLong(aesKey)
		if err != nil {
			return nil, err
		}
		encToken, err := c.RSAEncryptLong(c.token)
		if err != nil {
			return nil, err
		}
		headers["X-Ugreen-Security-Key"] = BuildSecurityKey(c.token)
		headers["X-Ugreen-Security-Code"] = secCode
		headers["X-Ugreen-Token"] = encToken
	}
	return headers, nil
}
