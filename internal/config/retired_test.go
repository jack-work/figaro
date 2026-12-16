package config

import (
	"strings"
	"testing"
)

func TestARetiredKeyIsRefusedNamingItsReplacement(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{
			name: "the old pool table",
			body: "[slot.pools.chat-groups]\nenabled = true\nslots = [\"w0\"]\n",
			want: "slot.pools.chat-groups was renamed worker.pools.chat-groups in figaro 0.69",
		},
		{
			name: "the old list of a pool's units",
			body: strings.Replace(poolBody, "workers = ", "slots = ", 1),
			want: "worker.pools.chat-groups.slots was renamed worker.pools.chat-groups.workers in figaro 0.69",
		},
		{name: "the old web endpoint table", body: "[door.web]\npath = \"/x.sock\"\n", want: "door.web was renamed endpoint.web in figaro 0.104; scripts/migrate-endpoint-config.pl renames it"},
		{name: "the old node endpoint table", body: "[door.tls]\nlisten = \"127.0.0.1:7443\"\n", want: "door.tls was renamed endpoint.tls in figaro 0.104"},
		{name: "the old outbox budget", body: "[door]\noutbox_budget_mib = 64\n", want: "door was renamed endpoint in figaro 0.104"},
		{name: "the old edge follow age", body: "door.edge_follow_max_age = \"1h\"\n", want: "door.edge_follow_max_age was renamed endpoint.edge_follow_max_age in figaro 0.104"},
		{name: "the old box endpoint", body: "[sandbox.boxes.judge]\nexec = \"/run/b/exec.sock\"\ndoor = \"/run/b/e.sock\"\n", want: "sandbox.boxes.judge.door was renamed sandbox.boxes.judge.endpoint in figaro 0.104"},
		{name: "the old web endpoint table in another case", body: "[Door.web]\npath = \"/x.sock\"\n", want: "Door.web was renamed endpoint.web in figaro 0.104"},
		{name: "the old box endpoint in another case", body: "[sandbox.boxes.judge]\nexec = \"/run/b/exec.sock\"\nDOOR = \"/run/b/e.sock\"\n", want: "sandbox.boxes.judge.DOOR was renamed sandbox.boxes.judge.endpoint in figaro 0.104"},
		{name: "the old host endpoint", body: "[sandbox.boxes.judge]\nexec = \"/run/b/exec.sock\"\nendpoint = \"/run/b/e.sock\"\nhost_door = \"/run/h/e.sock\"\n", want: "sandbox.boxes.judge.host_door was renamed sandbox.boxes.judge.host_endpoint in figaro 0.104"},
		{name: "the anonymous upstream", body: "[authz.upstream]\nissuer = \"https://auth.kelliher.info\"\nanonymous = true\n", want: "authz.upstream.anonymous was removed in figaro 0.104: the edge stamps an identity on a public request instead (Remote-User public, seated as user:public@<issuer scope>), and the policy grants that principal read and listen on aria:<id>"},
		{name: "the anonymous upstream switched off, in another case", body: "[authz.upstream]\nissuer = \"https://auth.kelliher.info\"\nAnonymous = false\n", want: "authz.upstream.Anonymous was removed in figaro 0.104"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadBody(t, c.body, "rou2")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error saying %q", err, c.want)
			}
		})
	}
}

func TestAConfigWithNoRetiredKeyLoads(t *testing.T) {
	if _, err := loadBody(t, poolBody, "rou2"); err != nil {
		t.Fatal(err)
	}
}
