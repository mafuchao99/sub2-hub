package crypto

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCipherEncryptDecrypt(t *testing.T) {
	c := NewCipher("super-secret-master-key")
	plain := "postgres://sub2_ro:pass@sub2api-postgres:5432/sub2api?sslmode=disable"

	enc, err := c.Encrypt(plain)
	require.NoError(t, err)
	assert.NotEqual(t, plain, enc)

	dec, err := c.Decrypt(enc)
	require.NoError(t, err)
	assert.Equal(t, plain, dec)

	// Tampered ciphertext must fail authentication
	_, err = c.Decrypt(enc + "A")
	require.Error(t, err)

	// Wrong key must fail decryption
	wrong := NewCipher("different-key")
	_, err = wrong.Decrypt(enc)
	require.Error(t, err)
}

func TestEmbedTokenSignAndVerify(t *testing.T) {
	secret := "embed-hmac-secret"
	now := time.Unix(1800000000, 0)

	token, err := SignEmbedToken(secret, EmbedClaims{
		UserID: 42,
		Role:   "user",
		Exp:    now.Add(5 * time.Minute).Unix(),
	})
	require.NoError(t, err)

	claims, err := VerifyEmbedToken(secret, token, now)
	require.NoError(t, err)
	assert.Equal(t, int64(42), claims.UserID)
	assert.Equal(t, "user", claims.Role)

	// Expired token must fail
	_, err = VerifyEmbedToken(secret, token, now.Add(10*time.Minute))
	require.Error(t, err)

	// Tampered signature must fail
	_, err = VerifyEmbedToken(secret, token+"x", now)
	require.Error(t, err)
}
