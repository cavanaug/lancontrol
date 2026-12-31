package wificli

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"

	"github.com/tink-crypto/tink-go/v2/daead/subtle"
)

const configCipherPrefix = "siv-v1:"

var configKeyEncoding = base64.RawURLEncoding.Strict()

func generateBackupKey(out io.Writer) error {
	key := make([]byte, subtle.AESSIVKeySize)
	defer clear(key)
	if _, err := rand.Read(key); err != nil {
		return invalid("could not generate a random backup key")
	}
	_, err := io.WriteString(out, configKeyEncoding.EncodeToString(key)+"\n")
	return err
}

type configCipher struct {
	primitive    *subtle.AESSIV
	key          []byte
	registryPath string // Empty only for in-memory allocation (e.g., direct test ciphers).
	wlanRegistry wlanIDMemoryRegistry
}

func newConfigCipher(encoded string) (*configCipher, error) {
	if len(encoded) != configKeyEncoding.EncodedLen(subtle.AESSIVKeySize) {
		return nil, invalid("backup key must be 64 random bytes encoded as unpadded base64url")
	}
	key, err := configKeyEncoding.DecodeString(encoded)
	if err != nil || len(key) != subtle.AESSIVKeySize || configKeyEncoding.EncodeToString(key) != encoded {
		clear(key)
		return nil, invalid("backup key must be 64 random bytes encoded as unpadded base64url")
	}
	primitive, err := subtle.NewAESSIV(key)
	if err != nil {
		clear(key)
		return nil, invalid("invalid backup key")
	}
	return &configCipher{primitive: primitive, key: key}, nil
}

func (c *configCipher) close() {
	if c != nil {
		clear(c.key)
	}
}

func configCredentialScope(wlan, credential string) []byte {
	encoded, _ := json.Marshal([3]string{"lancontrol:wlan:ascii7:siv-v1", wlan, credential})
	return encoded
}

func (c *configCipher) seal(wlan, credential, passphrase string) (string, error) {
	protected, err := c.primitive.EncryptDeterministically([]byte(passphrase), configCredentialScope(wlan, credential))
	if err != nil {
		return "", invalid("could not encrypt WLAN credential")
	}
	return configCipherPrefix + configKeyEncoding.EncodeToString(protected), nil
}

func (c *configCipher) open(wlan, credential, token string) (string, error) {
	payload, ok := strings.CutPrefix(token, configCipherPrefix)
	if !ok || len(payload) > configKeyEncoding.EncodedLen(63+16) {
		return "", invalid("invalid or unsupported ascii 7 credential format")
	}
	protected, err := configKeyEncoding.DecodeString(payload)
	if err != nil || configKeyEncoding.EncodeToString(protected) != payload {
		return "", invalid("invalid or unsupported ascii 7 credential format")
	}
	plain, err := c.primitive.DecryptDeterministically(protected, configCredentialScope(wlan, credential))
	if err != nil {
		return "", invalid("could not authenticate ascii 7 credential with the selected key and WLAN identity")
	}
	defer clear(plain)
	return string(plain), nil
}
