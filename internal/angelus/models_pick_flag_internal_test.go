package angelus

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jack-work/jkauthz"
	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/authz"
)

var pickFlagFixture = []struct {
	name      string
	picking   bool
	delegated bool
	key       string
	refused   bool
}{
	{name: "delegated pick writes system.model", picking: true, delegated: true, key: models.ModelKey},
	{name: "delegated pick writes system.provider", picking: true, delegated: true, key: models.ProviderKey},
	{name: "delegated pick may not write system.ttl", picking: true, delegated: true, key: "system.ttl", refused: true},
	{name: "delegated set outside a pick may not write system.model", delegated: true, key: models.ModelKey, refused: true},
	{name: "delegated set outside a pick may not write system.provider", delegated: true, key: models.ProviderKey, refused: true},
	{name: "delegated set writes a plain key", delegated: true, key: "mantra"},
	{name: "direct caller is not judged here", picking: true, key: "system.ttl"},
}

func TestThePickFlagOpensOnlyTheModelKeysForADelegatedCaller(t *testing.T) {
	user := jkauthz.Principal{Kind: jkauthz.KindUser, ID: "admin@auth.kelliher.info"}
	for _, row := range pickFlagFixture {
		sub := jkauthz.Subject{Principal: user}
		if row.delegated {
			sub.Groups = []string{"\x00delegated by service:figaro-gateway@auth.kelliher.info"}
		}
		ctx := authz.WithSubject(context.Background(), sub)
		if row.picking {
			ctx = context.WithValue(ctx, pickingModel{}, true)
		}
		patch := form.Build(form.Snapshot{}, map[string]json.RawMessage{row.key: json.RawMessage(`"1h"`)}, nil)
		err := refuseDelegatedChanges(ctx, form.Snapshot{}, &patch)
		if row.refused {
			require.Error(t, err, row.name)
		} else {
			require.NoError(t, err, row.name)
		}
	}
}
