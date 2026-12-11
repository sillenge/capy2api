package pool

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
)

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}
func randomHex(n int) string     { return hex.EncodeToString(randomBytes(n)) }
func randomString(n int) string  { return base64.RawURLEncoding.EncodeToString(randomBytes(n)) }
func hashSecret(s string) string { return sha256Hex(s) }
func sha256Hex(s string) string  { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:]) }

func vault(q stateQueries, create bool) (cipher.AEAD, error) {
	var vault struct {
		Version int    `json:"version"`
		Key     string `json:"key"`
	}
	err := readState(q, "", vaultDoc, &vault)
	if errors.Is(err, os.ErrNotExist) && create {
		vault.Version, vault.Key = 1, randomHex(32)
		err = putState(q, "", vaultDoc, vault)
	}
	if err != nil || vault.Version != 1 || !validHash.MatchString(vault.Key) {
		return nil, errors.New("密钥加密记录缺失或损坏，请检查数据目录和备份")
	}
	key, _ := hex.DecodeString(vault.Key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Only called inside the transaction that also saves the API key.
func createKeySecret(q stateQueries, p *Pool, k *Key) (string, error) {
	create := true
	for _, before := range p.Keys {
		if before.SealedSecret != "" {
			create = false
			break
		}
	}
	aead, err := vault(q, create)
	if err != nil {
		return "", err
	}
	secret := "sk-capy-" + randomString(32)
	hash := hashSecret(secret)
	iv := randomBytes(aead.NonceSize())
	sealed := aead.Seal(nil, iv, []byte(secret), []byte(k.ID+":"+hash))
	cut := len(sealed) - aead.Overhead()
	// v1 on disk: IV || tag || ciphertext.
	record := append(append(iv, sealed[cut:]...), sealed[:cut]...)
	k.Hash, k.Prefix, k.SealedSecret = hash, secret[:16], base64.RawURLEncoding.EncodeToString(record)
	return secret, nil
}

func (s *Store) readKeySecret(k Key) (string, error) {
	aead, err := vault(s.db, false)
	if err != nil {
		return "", err
	}
	data, err := base64.RawURLEncoding.DecodeString(k.SealedSecret)
	n, t := aead.NonceSize(), aead.Overhead()
	if err != nil || len(data) <= n+t {
		return "", errors.New("密钥无法解密")
	}
	sealed := append(append([]byte(nil), data[n+t:]...), data[n:n+t]...)
	plain, err := aead.Open(nil, data[:n], sealed, []byte(k.ID+":"+k.Hash))
	if err != nil || hashSecret(string(plain)) != k.Hash {
		return "", errors.New("密钥无法解密")
	}
	return string(plain), nil
}
