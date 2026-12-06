{ pkgs, self }:
pkgs.testers.runNixOSTest {
  name = "figaro-module";
  nodes.machine = {
    imports = [ self.nixosModules.default ];
    services.figaro = {
      enable = true;
      outfits.guest = {
        system = {
          ttl = "24h";
          keepalive = "24h";
        };
        greeting = "multi\nline \"quoted\" value";
      };
      credentials.present = "/run/secrets/figaro-present";
      credentials.later = "/run/secrets/figaro-later";
    };
    systemd.tmpfiles.rules = [
      "d /run/secrets 0750 root root -"
      "f /run/secrets/figaro-present 0400 root root - present-credential"
    ];
  };

  testScript = ''
    import json

    machine.wait_for_unit("figaro.service")
    machine.wait_until_succeeds("test -S /run/figaro/angelus.sock || ls /run/figaro | grep -q sock")

    # The declared outfit lands where the daemon looks for outfits.
    env = machine.succeed("systemctl show figaro.service -p Environment --value")
    config_dir = [kv.split("=", 1)[1] for kv in env.split() if kv.startswith("FIGARO_CONFIG_BASE=")][0]
    machine.succeed(f"test -f {config_dir}/outfits/guest.toml")
    print(machine.succeed(f"cat {config_dir}/outfits/guest.toml"))

    # The daemon resolves the outfit by name and the keys land on the form.
    def fig(cmd):
        return machine.succeed(f"runuser -u figaro -- env HOME=/var/lib/figaro figaro {cmd}")

    form_id = json.loads(fig("form new -O guest -S probe=1 -j"))["form_id"]
    state = json.loads(fig(f"state show {form_id} -j"))
    print(state)

    def key(path):
        node = state
        for part in path.split("."):
            node = node[part]
        return node

    assert key("system.ttl") == "24h", state
    assert key("system.keepalive") == "24h", state
    assert key("greeting") == "multi\nline \"quoted\" value", state

    # An outfit the module did not declare is refused, not silently empty.
    machine.fail("runuser -u figaro -- env HOME=/var/lib/figaro figaro form new -O undeclared -S probe=1 -j")

    # A host credential whose file is missing starts the angelus with it
    # empty; a restart once the file exists hands over its value.
    creds = "/run/credentials/figaro.service"
    machine.wait_until_succeeds("systemctl is-active figaro.service")
    assert machine.succeed(f"cat {creds}/present").strip() == "present-credential"
    assert machine.succeed(f"wc -c < {creds}/later").strip() == "0"
    machine.succeed("printf later-credential > /run/secrets/figaro-later && chmod 0400 /run/secrets/figaro-later")
    machine.succeed("systemctl restart figaro.service")
    machine.wait_until_succeeds("systemctl is-active figaro.service")
    assert machine.succeed(f"cat {creds}/later").strip() == "later-credential"
  '';
}
