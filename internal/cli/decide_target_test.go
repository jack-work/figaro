package cli

import (
	"context"
	"testing"
)

// Inside an aria FIGARO_ARIA is always set, so -A must outrank it for decide
// to be stateless there, as its help says.
func TestDecideTargetUnderAbsoluteIgnoresTheEnvAria(t *testing.T) {
	saveFlag, saveForce, saveEnv := noBindFlag, forceBind, noBindEnv
	t.Cleanup(func() { noBindFlag, forceBind, noBindEnv = saveFlag, saveForce, saveEnv })
	acli, aria := longAria(t, 1)
	const other = "0123456789abcdef0123456789abcdef"
	cases := []struct {
		name                         string
		noBindFlag, noBindEnv, force bool
		plan                         decidePlan
		want                         string
	}{
		{name: "env aria, no flags", want: aria},
		{name: "env aria, -A", noBindFlag: true, want: ""},
		{name: "env aria, FIGARO_NO_BIND", noBindEnv: true, want: ""},
		{name: "env aria, -A --bind", noBindFlag: true, force: true, want: aria},
		{name: "env aria, -A --id", noBindFlag: true, plan: decidePlan{id: other}, want: other},
		{name: "env aria, --outfit", plan: decidePlan{outfit: "core"}, want: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("FIGARO_ARIA", aria)
			noBindFlag, noBindEnv, forceBind = c.noBindFlag, c.noBindEnv, c.force
			got, err := decideTarget(context.Background(), acli, c.plan)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Fatalf("decideTarget = %q, want %q", got, c.want)
			}
		})
	}
}
