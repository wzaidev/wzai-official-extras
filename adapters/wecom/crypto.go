package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// wecomSignature computes SHA1 over the sorted (token, timestamp, nonce,
// encrypt) tuple, the WeCom/WeChat callback signature scheme.
func wecomSignature(token, timestamp, nonce, encrypt string) string {
	parts := []string{token, timestamp, nonce, encrypt}
	sort.Strings(parts)
	h := sha1.Sum([]byte(strings.Join(parts, "")))
	return hex.EncodeToString(h[:])
}

// verifyWecomSignature compares the computed signature with expected using a
// constant-time comparison.
func verifyWecomSignature(token, timestamp, nonce, encrypt, expected string) bool {
	if strings.TrimSpace(expected) == "" {
		return false
	}
	want := wecomSignature(token, timestamp, nonce, encrypt)
	return subtle.ConstantTimeCompare([]byte(want), []byte(strings.ToLower(strings.TrimSpace(expected)))) == 1
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	if blockSize <= 0 {
		blockSize = 16
	}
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
	if blockSize <= 0 {
		blockSize = 16
	}
	if len(data) == 0 || len(data)%aes.BlockSize != 0 {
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

func aesCBCDecrypt(key, ciphertext []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("invalid AES key length %d", len(key))
	}
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("ciphertext is not a multiple of the AES block size")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, key[:aes.BlockSize]).CryptBlocks(plain, ciphertext)
	return pkcs7Unpad(plain, 32)
}

func aesCBCEncrypt(key, plaintext []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("invalid AES key length %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	padded := pkcs7Pad(plaintext, 32)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, key[:aes.BlockSize]).CryptBlocks(out, padded)
	return out, nil
}

// decryptWecomEnvelope verifies the signature and decrypts an encrypted
// WeCom/WeChat payload into its plaintext message plus receiveid check.
func decryptWecomEnvelope(encrypted, token, timestamp, nonce, msgSignature, receiveID string, key []byte) ([]byte, error) {
	if !verifyWecomSignature(token, timestamp, nonce, encrypted, msgSignature) {
		return nil, errors.New("invalid signature")
	}
	ciphertext, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encrypted))
	if err != nil {
		return nil, errors.New("invalid base64 ciphertext")
	}
	plain, err := aesCBCDecrypt(key, ciphertext)
	if err != nil {
		return nil, err
	}
	// Layout: random(16) + network-order length(4) + message + receiveid.
	if len(plain) < 20 {
		return nil, errors.New("decrypted payload is too short")
	}
	msgLen := int(binary.BigEndian.Uint32(plain[16:20]))
	if msgLen < 0 || 20+msgLen > len(plain) {
		return nil, errors.New("decrypted payload length is invalid")
	}
	msg := plain[20 : 20+msgLen]
	gotReceiveID := string(plain[20+msgLen:])
	if gotReceiveID != receiveID {
		return nil, errors.New("receiveid mismatch")
	}
	return msg, nil
}

// encryptWecomEnvelope builds the encrypted payload and signature used by
// tests and by callback replies.
func encryptWecomEnvelope(message []byte, token, timestamp, nonce, receiveID string, key []byte) (string, string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", "", err
	}
	plain := make([]byte, 0, 16+4+len(message)+len(receiveID)+32)
	plain = append(plain, random[:]...)
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(message)))
	plain = append(plain, lenBuf[:]...)
	plain = append(plain, message...)
	plain = append(plain, receiveID...)
	ciphertext, err := aesCBCEncrypt(key, plain)
	if err != nil {
		return "", "", err
	}
	encrypted := base64.StdEncoding.EncodeToString(ciphertext)
	return encrypted, wecomSignature(token, timestamp, nonce, encrypted), nil
}

// ---- XML payloads ----

type wecomEnvelopeXML struct {
	XMLName    xml.Name `xml:"xml"`
	ToUserName string   `xml:"ToUserName"`
	Encrypt    string   `xml:"Encrypt"`
	AgentID    string   `xml:"AgentID"`
}

type wecomMessageXML struct {
	XMLName      xml.Name `xml:"xml"`
	ToUserName   string   `xml:"ToUserName"`
	FromUserName string   `xml:"FromUserName"`
	CreateTime   string   `xml:"CreateTime"`
	MsgType      string   `xml:"MsgType"`
	Content      string   `xml:"Content"`
	MsgID        string   `xml:"MsgId"`
	MsgDataID    string   `xml:"MsgDataId"`
	AgentID      string   `xml:"AgentID"`
	PicURL       string   `xml:"PicUrl"`
	MediaID      string   `xml:"MediaId"`
	Format       string   `xml:"Format"`
	Recognition  string   `xml:"Recognition"`
	ThumbMediaID string   `xml:"ThumbMediaId"`
	Event        string   `xml:"Event"`
	EventKey     string   `xml:"EventKey"`
	TaskID       string   `xml:"TaskId"`
	ResponseCode string   `xml:"ResponseCode"`
	Latitude     string   `xml:"Latitude"`
	Longitude    string   `xml:"Longitude"`
	Label        string   `xml:"Label"`
	Title        string   `xml:"Title"`
	Description  string   `xml:"Description"`
	URL          string   `xml:"Url"`
	EventToken   string   `xml:"Token"`
	OpenKfID     string   `xml:"OpenKfId"`
	CardType     string   `xml:"CardType"`
	ButtonKey    string   `xml:"ButtonKey"`
	FileName     string   `xml:"FileName"`
	SelectedType string   `xml:"SelectedType"`
}
