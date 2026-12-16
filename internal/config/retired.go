package config

import (
	"fmt"
	"strings"

	"github.com/BurntSushi/toml"
)

type retiredKey struct {
	old     []string
	new     []string
	release string
	tool    string
	removed string
}

var retiredKeys = []retiredKey{
	{old: []string{"slot"}, new: []string{"worker"}, release: "0.69"},
	{old: []string{"worker", "pools", "*", "slots"}, new: []string{"worker", "pools", "*", "workers"}, release: "0.69"},
	{old: []string{"door"}, new: []string{"endpoint"}, release: "0.104", tool: endpointMigration},
	{old: []string{"sandbox", "boxes", "*", "door"}, new: []string{"sandbox", "boxes", "*", "endpoint"}, release: "0.104", tool: endpointMigration},
	{old: []string{"sandbox", "boxes", "*", "host_door"}, new: []string{"sandbox", "boxes", "*", "host_endpoint"}, release: "0.104", tool: endpointMigration},
	{old: []string{"authz", "upstream", "anonymous"}, release: "0.104", removed: "the edge stamps an identity on a public request instead (Remote-User public, seated as user:public@<issuer scope>), and the policy grants that principal read and listen on aria:<id>"},
}

const endpointMigration = "scripts/migrate-endpoint-config.pl"

func (r retiredKey) match(k toml.Key) (oldName, newName string, ok bool) {
	if len(k) < len(r.old) {
		return "", "", false
	}
	oldPath := make([]string, len(r.old))
	newPath := make([]string, len(r.new))
	for i, part := range r.old {
		switch {
		case part == "*":
			oldPath[i] = k[i]
		case !strings.EqualFold(part, k[i]):
			return "", "", false
		default:
			oldPath[i] = k[i]
		}
	}
	for i, part := range r.new {
		if part == "*" {
			newPath[i] = k[i]
		} else {
			newPath[i] = part
		}
	}
	tail := k[len(r.old):]
	return strings.Join(append(oldPath, tail...), "."), strings.Join(append(newPath, tail...), "."), true
}

func refuseRetiredKeys(md toml.MetaData) error {
	for _, k := range md.Undecoded() {
		for _, r := range retiredKeys {
			if oldName, newName, ok := r.match(k); ok {
				if r.removed != "" {
					return fmt.Errorf("%s was removed in figaro %s: %s", oldName, r.release, r.removed)
				}
				if r.tool != "" {
					return fmt.Errorf("%s was renamed %s in figaro %s; %s renames it in the file (nothing reads the old name)", oldName, newName, r.release, r.tool)
				}
				return fmt.Errorf("%s was renamed %s in figaro %s; rename it in the file (nothing reads the old name)", oldName, newName, r.release)
			}
		}
	}
	return nil
}
