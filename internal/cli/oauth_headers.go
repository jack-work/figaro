package cli

import (
	"errors"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/jack-work/figaro/internal/config"
)

func persistLoginHeaders(loaded *config.Loaded, name string, headers map[string]string) error {
	if len(headers) == 0 {
		return nil
	}
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	if err := loaded.RefuseProviderHeaders(name, names); err != nil {
		return err
	}
	refuse := errors.New("oauth: could not save login account metadata; login is not complete")
	path := loaded.ProviderAuthPath(name)
	var doc map[string]any
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return refuse
	}
	if _, err := toml.Decode(string(data), &doc); err != nil {
		return refuse
	}
	if v, exists := doc["headers"]; exists {
		if _, ok := v.(map[string]any); !ok {
			return refuse
		}
	}
	existing, _ := doc["headers"].(map[string]any)
	var edits []config.Edit
	for k, v := range headers {
		for have := range existing {
			if strings.EqualFold(have, k) && have != k {
				edits = append(edits, config.DeleteKey("headers", have))
			}
		}
		edits = append(edits, config.SetKey(v, "headers", k))
	}
	if config.EditTOMLFile(path, 0o600, edits...) != nil {
		return refuse
	}
	return nil
}
