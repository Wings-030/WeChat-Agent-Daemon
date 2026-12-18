package weixinoc

import (
	"bytes"
	"crypto/aes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// encryptAES128ECB pads plaintext with PKCS7 and encrypts using AES-128-ECB
// as required by the weixin_oc CDN protocol.
func encryptAES128ECB(plaintext, key []byte) ([]byte, error) {
	if len(key) != 16 {
		return nil, fmt.Errorf("weixinoc: aes-128 key must be 16 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	padded := pkcs7Pad(plaintext, aes.BlockSize)
	out := make([]byte, len(padded))
	for off := 0; off < len(padded); off += aes.BlockSize {
		block.Encrypt(out[off:off+aes.BlockSize], padded[off:off+aes.BlockSize])
	}
	return out, nil
}

// decryptAES128ECB decrypts AES-128-ECB ciphertext and strips PKCS7 padding.
func decryptAES128ECB(ciphertext, key []byte) ([]byte, error) {
	if len(key) != 16 {
		return nil, fmt.Errorf("weixinoc: aes-128 key must be 16 bytes, got %d", len(key))
	}
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("weixinoc: invalid ciphertext length %d", len(ciphertext))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(ciphertext))
	for off := 0; off < len(ciphertext); off += aes.BlockSize {
		block.Decrypt(plain[off:off+aes.BlockSize], ciphertext[off:off+aes.BlockSize])
	}
	return pkcs7Unpad(plain, aes.BlockSize)
}

// parseInboundAESKey parses either a direct 32-char hex key (image_item.aeskey)
// or a base64-encoded media.aes_key (which decodes to either 16 raw bytes or
// 32 ASCII hex bytes).
func parseInboundAESKey(rawHex, b64Key string) ([]byte, error) {
	if h := strings.TrimSpace(rawHex); h != "" {
		decoded, err := hex.DecodeString(h)
		if err == nil && len(decoded) == 16 {
			return decoded, nil
		}
	}
	b64Key = strings.TrimSpace(b64Key)
	if b64Key == "" {
		return nil, fmt.Errorf("weixinoc: missing aes key")
	}
	decoded, err := base64.StdEncoding.DecodeString(b64Key)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(b64Key)
		if err != nil {
			return nil, fmt.Errorf("weixinoc: decode base64 aes_key: %w", err)
		}
	}
	if len(decoded) == 16 {
		return decoded, nil
	}
	if len(decoded) == 32 {
		key, err := hex.DecodeString(string(decoded))
		if err == nil && len(key) == 16 {
			return key, nil
		}
	}
	return nil, fmt.Errorf("weixinoc: unsupported decoded aes_key length %d", len(decoded))
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	padLen := blockSize - (len(data) % blockSize)
	if padLen == 0 {
		padLen = blockSize
	}
	padding := bytes.Repeat([]byte{byte(padLen)}, padLen)
	return append(append([]byte(nil), data...), padding...)
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, fmt.Errorf("weixinoc: invalid padded length %d", len(data))
	}
	padLen := int(data[len(data)-1])
	if padLen == 0 || padLen > blockSize || padLen > len(data) {
		return nil, fmt.Errorf("weixinoc: invalid pkcs7 padding %d", padLen)
	}
	for _, b := range data[len(data)-padLen:] {
		if int(b) != padLen {
			return nil, fmt.Errorf("weixinoc: corrupt pkcs7 padding")
		}
	}
	return data[:len(data)-padLen], nil
}
