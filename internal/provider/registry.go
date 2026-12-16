package provider

import (
	"context"
	"encoding/json"
	"sort"
	"text/template"

	"github.com/jack-work/figaro/internal/arialog"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/auth"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/formguard"
)

type Registration struct {
	Name         string
	DefaultModel string
	EnvVar       string
	EnvVars      []string
	HasOAuth     bool
	LoginHint    string
	Declared     bool
	OAuth        *auth.OAuthSettings

	Login func(ctx context.Context, loaded *config.Loaded, c auth.Console) error

	Build func(BuildContext) (Provider, error)

	Configured func(*config.Loaded) bool

	ExchangeGrant string

	ExchangeURL func(*config.Loaded) string
}

type BuildContext struct {
	Loaded         *config.Loaded
	Knobs          Knobs
	Resolver       auth.TokenResolver
	Templates      *template.Template
	OpenTranslator func(string, string) (arialog.Log[[]json.RawMessage], error)
	Models         form.Snapshot
	OpenPresent    func() PresentForm
}

type PresentForm interface {
	Present() (form.Snapshot, uint64)
	ApplyPresent(form.Patch, []formguard.Guard) (uint64, error)
}

var registry = map[string]*Registration{}

func Register(r *Registration) { registry[r.Name] = r }

func (r *Registration) CredentialEnvs() []string {
	if r == nil {
		return nil
	}
	if len(r.EnvVars) > 0 {
		return r.EnvVars
	}
	if r.EnvVar != "" {
		return []string{r.EnvVar}
	}
	return nil
}

func Lookup(name string) *Registration { return registry[name] }

func (r *Registration) IsConfigured(loaded *config.Loaded) bool {
	return r != nil && (r.Configured == nil || r.Configured(loaded))
}

func Names() []string {
	out := make([]string, 0, len(registry))
	for k := range registry {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func ConfiguredNames(loaded *config.Loaded) []string {
	out := make([]string, 0, len(registry))
	for k, r := range registry {
		if r.IsConfigured(loaded) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
