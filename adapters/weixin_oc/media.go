package main

import (
	"crypto/aes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/url"
	"strconv"
	"strings"
)

const (
	ilinkChannelVersion = "2.4.10"
	// int.from_bytes(bytes((2, 4, 10)), "big") == 0x02040A
	ilinkAppClientVersion = (2 << 16) | (4 << 8) | 10
)

func ilinkBaseInfo() map[string]any {
	return map[string]any{
		"channel_version": ilinkChannelVersion,
		"bot_agent":       "wzai",
	}
}

func randomWechatUIN() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		binary.BigEndian.PutUint32(b[:], uint32(ilinkAppClientVersion))
	}
	n := binary.BigEndian.Uint32(b[:])
	return base64.StdEncoding.EncodeToString([]byte(strconv.FormatUint(uint64(n), 10)))
}

func buildIlinkHeaders(token string, tokenRequired bool) map[string]string {
	h := map[string]string{
		"iLink-App-Id":            "bot",
		"iLink-App-ClientVersion": strconv.Itoa(ilinkAppClientVersion),
		"Content-Type":            "application/json",
		"AuthorizationType":       "ilink_bot_token",
		"X-WECHAT-UIN":            randomWechatUIN(),
	}
	if tokenRequired && token != "" {
		h["Authorization"] = "Bearer " + token
	}
	return h
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		// Deterministic fallback; crypto/rand failures are extremely rare.
		ver := ilinkAppClientVersion
		for i := range b {
			b[i] = byte((ver >> uint((i%4)*8)) & 0xff)
		}
	}
	return hex.EncodeToString(b)
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - (len(data) % blockSize)
	if pad == 0 {
		pad = blockSize
	}
	out := make([]byte, 0, len(data)+pad)
	out = append(out, data...)
	for i := 0; i < pad; i++ {
		out = append(out, byte(pad))
	}
	return out
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("invalid padded length")
	}
	pad := int(data[len(data)-1])
	if pad < 1 || pad > blockSize || pad > len(data) {
		return nil, errors.New("invalid PKCS7 padding")
	}
	for _, b := range data[len(data)-pad:] {
		if int(b) != pad {
			return nil, errors.New("invalid PKCS7 padding bytes")
		}
	}
	return data[:len(data)-pad], nil
}

func aesECBEncrypt(key, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	padded := pkcs7Pad(plaintext, aes.BlockSize)
	out := make([]byte, len(padded))
	for i := 0; i < len(padded); i += aes.BlockSize {
		block.Encrypt(out[i:i+aes.BlockSize], padded[i:i+aes.BlockSize])
	}
	return out, nil
}

func aesECBDecrypt(key, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("ciphertext is not a multiple of the AES block size")
	}
	out := make([]byte, len(ciphertext))
	for i := 0; i < len(ciphertext); i += aes.BlockSize {
		block.Decrypt(out[i:i+aes.BlockSize], ciphertext[i:i+aes.BlockSize])
	}
	return pkcs7Unpad(out, aes.BlockSize)
}

// parseMediaAESKey mirrors AstrBot's WeixinOCClient.parse_media_aes_key:
// either base64 of raw 16 bytes, or base64 of a 32-char hex string.
func parseMediaAESKey(raw string) ([]byte, error) {
	normalized := strings.TrimSpace(raw)
	if normalized == "" {
		return nil, errors.New("empty media aes key")
	}
	padded := normalized
	if m := len(padded) % 4; m != 0 {
		padded += strings.Repeat("=", 4-m)
	}
	decoded, err := base64.StdEncoding.DecodeString(padded)
	if err != nil {
		return nil, errors.New("unsupported media aes key encoding")
	}
	if len(decoded) == 16 {
		return decoded, nil
	}
	if len(decoded) == 32 && isHexString(string(decoded)) {
		return hex.DecodeString(string(decoded))
	}
	return nil, errors.New("unsupported media aes key format")
}

func isHexString(s string) bool {
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func buildCDNUploadURL(cdnBase, uploadParam, fileKey string) string {
	return strings.TrimRight(cdnBase, "/") + "/upload?encrypted_query_param=" + url.QueryEscape(uploadParam) + "&filekey=" + url.QueryEscape(fileKey)
}

func buildCDNDownloadURL(cdnBase, encryptedQueryParam string) string {
	return strings.TrimRight(cdnBase, "/") + "/download?encrypted_query_param=" + url.QueryEscape(encryptedQueryParam)
}

// DecryptMedia decrypts an iLink CDN media payload with the media key value.
func decryptMediaPayload(encrypted []byte, aesKeyValue string) ([]byte, error) {
	key, err := parseMediaAESKey(aesKeyValue)
	if err != nil {
		return nil, err
	}
	return aesECBDecrypt(key, encrypted)
}

// encryptMediaForTest is a small helper around the same AES-ECB scheme used
// by iLink CDN uploads; kept here so tests exercise identical padding.
func encryptMediaPayload(raw []byte, key []byte) ([]byte, error) {
	return aesECBEncrypt(key, raw)
}

func resolveSegmentMedia(seg Segment) ([]byte, string, error) {
	var data []byte
	name := ""
	ref := ""
	if seg.Attach != nil {
		if len(seg.Attach.Data) > 0 {
			data = append([]byte(nil), seg.Attach.Data...)
		}
		name = strings.TrimSpace(seg.Attach.Name)
		if seg.Attach.URL != "" {
			ref = strings.TrimSpace(seg.Attach.URL)
		}
	}
	if len(data) == 0 && seg.Data != nil {
		ref = firstNonEmptyStr(ref, seg.Data["url"], seg.Data["file"])
		if name == "" {
			name = seg.Data["name"]
		}
	}
	if len(data) > 0 {
		if len(data) > maxMediaBytes {
			return nil, "", errors.New("media too large")
		}
		if name == "" {
			name = "media.bin"
		}
		return data, name, nil
	}
	if ref == "" {
		return nil, "", errors.New("media segment has no data or http(s) url")
	}
	u, err := url.Parse(ref)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, "", errors.New("media segment has no data or http(s) url")
	}
	return fetchURLBytes(ref)
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
