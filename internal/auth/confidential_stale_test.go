package auth

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/stretchr/testify/require"
)

func sealedForFake(token string) string {
	return "AGE-ENC[" + base64.StdEncoding.EncodeToString([]byte(token)) + "]"
}

func writeConfidential(t *testing.T, path, access string) {
	t.Helper()
	doc := confidentialTOML{
		TokenURL:     "https://issuer.example/token",
		ClientID:     "client",
		AccessToken:  sealedForFake(access),
		RefreshToken: sealedForFake("refresh"),
		IssuedAt:     time.Now().UnixMilli(),
		ExpiresAt:    time.Now().Add(time.Hour).UnixMilli(),
	}
	var buf bytes.Buffer
	require.NoError(t, toml.NewEncoder(&buf).Encode(doc))
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o600))
}

func TestAConfidentialLoginRewrittenToTheSameSizeAndMtimeIsReadAgain(t *testing.T) {
	stateDir := t.TempDir()
	o := &OAuth{Hush: fakeSealingHush(t), Name: "gw", StateDir: stateDir}
	path, err := confidentialPath(stateDir, "gw")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))

	writeConfidential(t, path, "aaaa")
	before, err := os.Stat(path)
	require.NoError(t, err)
	tok, ok, err := o.tryResolveConfidential()
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "aaaa", tok)

	writeConfidential(t, path, "bbbb")
	require.NoError(t, os.Chtimes(path, before.ModTime(), before.ModTime()))
	tok, ok, err = o.tryResolveConfidential()
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "bbbb", tok, "the rewrite kept the old size and mtime and the cached login still answered")
}

func TestAnUnchangedConfidentialLoginIsNotDecryptedAgain(t *testing.T) {
	stateDir := t.TempDir()
	o := &OAuth{Hush: fakeSealingHush(t), Name: "gw", StateDir: stateDir}
	path, err := confidentialPath(stateDir, "gw")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	writeConfidential(t, path, "aaaa")

	_, _, err = o.tryResolveConfidential()
	require.NoError(t, err)
	first := o.conf
	_, _, err = o.tryResolveConfidential()
	require.NoError(t, err)
	require.Same(t, first, o.conf, "an identical file must keep the decrypted cache")
}
