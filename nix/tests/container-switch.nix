{ pkgs, self }:
let
  figaro = self.packages.${pkgs.stdenv.hostPlatform.system}.figaro;
  second = pkgs.symlinkJoin {
    name = "figaro-second-build";
    paths = [ figaro ];
    meta.mainProgram = "figaro";
  };
in
pkgs.testers.runNixOSTest {
  name = "figaro-container-switch";

  nodes.host =
    { lib, ... }:
    {
      imports = [ self.nixosModules.container ];
      virtualisation.memorySize = 2048;
      virtualisation.useNixStoreImage = true;
      systemd.services.register-nix-paths.enable = lib.mkForce false;
      services.figaro-container = {
        enable = true;
        package = figaro;
        externalInterface = "eth1";
        memoryMax = "1G";
        figaro.services.figaro.settings = {
          endpoint.web = {
            path = "/run/figaro/web.sock";
            authn = "upstream";
          };
          authz.upstream.issuer = "https://auth.test";
        };
      };
      systemd.tmpfiles.rules = [
        "d /nix/var/nix/db 0755 root root -"
        "d /nix/var/nix/daemon-socket 0755 root root -"
      ];
      environment.systemPackages = [
        figaro
        pkgs.curl
      ];
      specialisation.second.configuration.services.figaro-container = {
        package = lib.mkForce second;
        figaro.systemd.services.figaro.serviceConfig.ExecStartPre = [ "${pkgs.coreutils}/bin/sleep 5" ];
      };
      specialisation.flags.configuration.containers.figaro.extraFlags = [ "--setenv=FIXTURE=nspawn" ];
    };

  testScript = ''
    def inside(cmd):
        return host.succeed(f"nixos-container run figaro -- {cmd}")

    def prop(unit, name):
        return host.succeed(f"systemctl show -p {name} --value {unit}").strip()

    def leader():
        return host.succeed("machinectl show figaro -p Leader --value").strip()

    def endpoint_call():
        host.succeed(
            "${pkgs.util-linux}/bin/setpriv --reuid=526289 --regid=526289 --clear-groups "
            "env HOME=/tmp FIGARO_RUNTIME_DIR=/run/figaro-endpoint FIGARO_NO_SELF_SPAWN=1 figaro list -j"
        )

    def web():
        return host.succeed(
            "curl -s -o /dev/null -w '%{http_code}' --max-time 60 --unix-socket /run/figaro-endpoint/web.sock http://endpoint/"
        ).strip()

    def switch(toplevel, unit):
        host.succeed(f"systemd-run --unit={unit} --service-type=exec {toplevel}/bin/switch-to-configuration test")
        host.wait_until_fails(f"systemctl is-active {unit}", timeout=600)
        print(host.succeed(f"journalctl -u {unit} --no-pager -o cat"))
        return prop(unit, "Result")

    host.wait_for_unit("container@figaro.service")
    host.wait_until_succeeds("nixos-container run figaro -- systemctl is-active figaro.service", timeout=180)
    host.wait_until_succeeds("test -S /run/figaro-endpoint/angelus.sock && test -S /run/figaro-endpoint/web.sock", timeout=60)
    base = host.succeed("readlink -f /run/current-system").strip()

    with subtest("container@figaro stops within the inner stop plus the guest's shutdown"):
        assert prop("container@figaro.service", "TimeoutStopUSec") == "1min 50s"
        assert prop("container@figaro.service", "TimeoutStartUSec") == "30min"

    with subtest("inside, both endpoints are sockets the guest's systemd holds"):
        for s in ("figaro.socket", "figaro-web.socket"):
            inside(f"systemctl is-active {s}")
        endpoint_call()
        assert web() != "000"

    with subtest("a figaro-only change reloads the container: same leader, the daemon restarted on the new build, calls meanwhile answered"):
        before_leader = leader()
        before_invocation = prop("container@figaro.service", "InvocationID")
        sockets = {s: inside(f"systemctl show -p InvocationID --value {s}").strip() for s in ("figaro.socket", "figaro-web.socket")}
        host.succeed(f"systemd-run --unit=switch-second --service-type=exec {base}/specialisation/second/bin/switch-to-configuration test")
        host.wait_until_succeeds(
            "nixos-container run figaro -- systemctl show -p ActiveState --value figaro.service | grep -qx activating", timeout=300
        )
        assert web() != "000"
        endpoint_call()
        host.wait_until_fails("systemctl is-active switch-second", timeout=600)
        print(host.succeed("journalctl -u switch-second --no-pager -o cat"))
        assert prop("switch-second", "Result") == "success"
        assert "reload" in host.succeed("journalctl -u container@figaro.service --no-pager -o cat | grep -i reload").lower()
        assert leader() == before_leader, "the container was restarted"
        assert prop("container@figaro.service", "InvocationID") == before_invocation
        assert "${second}" in inside("systemctl show -p ExecStart --value figaro.service")
        for s, inv in sockets.items():
            assert inside(f"systemctl show -p InvocationID --value {s}").strip() == inv, f"the inner switch restarted {s}"
        endpoint_call()

    with subtest("an nspawn-level change restarts the container"):
        before_leader = leader()
        assert switch(f"{base}/specialisation/flags", "switch-flags") == "success"
        host.wait_until_succeeds("nixos-container run figaro -- systemctl is-active figaro.service", timeout=180)
        assert leader() != before_leader, "an extraFlags change did not restart the container"
        endpoint_call()
  '';
}
