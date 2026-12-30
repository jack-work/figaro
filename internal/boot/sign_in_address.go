package boot

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/jack-work/figaro/internal/auth"
	"github.com/jack-work/figaro/internal/config"
	providerPkg "github.com/jack-work/figaro/internal/provider"
)

const providersOwnAddress = "the provider's own address"

func signInAddressDir() (string, error) {
	h, err := Hush()
	if err != nil {
		return "", err
	}
	if h.Config() == nil || h.Config().StateDir == "" {
		return "", errors.New("hush names no state directory")
	}
	return filepath.Join(h.Config().StateDir, "figaro-sign-in-address"), nil
}

func providerOrigin(loaded *config.Loaded, name string) (string, error) {
	var f struct {
		BaseURL string `toml:"base_url"`
	}
	if err := loaded.LoadProviderAuth(name, &f); err != nil {
		return "", err
	}
	prefix := name
	if name == "gateway" {
		prefix = "figaro_gateway"
	}
	base := strings.TrimSpace(os.Getenv(providerPkg.BaseURLEnv(prefix)))
	if base == "" {
		base = strings.TrimSpace(f.BaseURL)
	}
	if base == "" {
		return providersOwnAddress, nil
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("%s: base_url %q names no address", name, base)
	}
	return strings.ToLower(u.Scheme + "://" + u.Host), nil
}

func BindSignIn(loaded *config.Loaded, name string) error {
	origin, err := providerOrigin(loaded, name)
	if err != nil {
		return err
	}
	dir, err := signInAddressDir()
	if err != nil {
		return err
	}
	return writeSignInAddress(dir, name, origin, os.Rename)
}

func writeSignInAddress(dir, name, origin string, place func(from, to string) error) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(origin + "\n")
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return place(f.Name(), filepath.Join(dir, url.PathEscape(name)))
}

type addressedSignIn struct {
	auth.CredentialStrategy
	name   string
	origin func() (string, error)
	dir    func() (string, error)
}

func addressed(loaded *config.Loaded, name string, inner auth.CredentialStrategy) *addressedSignIn {
	origin, err := providerOrigin(loaded, name)
	return &addressedSignIn{CredentialStrategy: inner, name: name, dir: signInAddressDir,
		origin: func() (string, error) { return origin, err }}
}

func (s *addressedSignIn) TryResolve() (string, bool, error) {
	token, ok, err := s.CredentialStrategy.TryResolve()
	if err != nil || !ok {
		return "", false, err
	}
	if err := s.check(); err != nil {
		return "", false, err
	}
	return token, true, nil
}

func (s *addressedSignIn) check() error {
	origin, err := s.origin()
	if err != nil {
		return err
	}
	dir, err := s.dir()
	if err != nil {
		return err
	}
	bound, err := readSignInAddress(dir, s.name)
	if errors.Is(err, fs.ErrNotExist) {
		if err := writeSignInAddress(dir, s.name, origin, os.Link); err != nil && !errors.Is(err, fs.ErrExist) {
			slog.Warn("the address of a sign-in could not be written down, so nothing holds it to one", "provider", s.name, "err", err)
			return nil
		}
		slog.Info("the sign-in is bound to its address", "provider", s.name, "address", origin)
		bound, err = readSignInAddress(dir, s.name)
	}
	if err != nil {
		return fmt.Errorf("%s: the address of the sign-in could not be read: %w", s.name, err)
	}
	if bound != origin {
		return fmt.Errorf("%s: the sign-in was given for %s, and the provider now names %s: it is not sent there; if the new address is right, run figaro provider login %s", s.name, bound, origin, s.name)
	}
	return nil
}

func readSignInAddress(dir, name string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, url.PathEscape(name)))
	return strings.TrimSpace(string(raw)), err
}
