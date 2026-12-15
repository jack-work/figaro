{ pkgs, self }:
let
  figaro = self.packages.${pkgs.stdenv.hostPlatform.system}.figaro;
  second = pkgs.symlinkJoin {
    name = "figaro-second-build";
    paths = [ figaro ];
    meta.mainProgram = "figaro";
  };
  # Holds the store lock with an angelus's record, as a self-spawned daemon
  # that took the store first would.
  storeHolder = pkgs.writeScript "figaro-store-holder" ''
    #!${pkgs.python3}/bin/python3
    import fcntl, os, time
    f = open("/var/lib/figaro/.daemon.lock", "a+b")
    fcntl.flock(f, fcntl.LOCK_EX)
    f.truncate(16)
    os.pwrite(f.fileno(), (f"{os.getpid():<31}\nangelus\n").encode(), 16)
    open("/var/lib/figaro/holder-ready", "w").close()
    time.sleep(3600)
  '';
  # The real build, refused by its store: the sidecar is put a generation
  # ahead (kept aside once, so the test can put it back), which the start
  # refuses before opening anything, answering every queued call and exiting
  # 78.
  futureStore = pkgs.writeShellScript "figaro-store-from-the-future" ''
    schema=/var/lib/figaro/arias/schema.json
    if [ ! -e "$schema.held" ]; then
      ${pkgs.coreutils}/bin/cp -p "$schema" "$schema.held"
      ${pkgs.gnused}/bin/sed -i 's/"store-version": *[0-9]*/"store-version": 99/' "$schema"
    fi
  '';
in
pkgs.testers.runNixOSTest {
  name = "figaro-switch";

  nodes.machine =
    { lib, ... }:
    {
      imports = [ self.nixosModules.default ];
      services.figaro = {
        enable = true;
        settings = {
          endpoint.web = {
            path = "/run/figaro/web.sock";
            authn = "upstream";
          };
          authz.upstream.issuer = "https://auth.test";
        };
      };
      environment.systemPackages = [ pkgs.curl ];
      specialisation.second.configuration = {
        services.figaro.package = lib.mkForce second;
        systemd.services.figaro.serviceConfig.ExecStartPre = [ "${pkgs.coreutils}/bin/sleep 5" ];
      };
      specialisation.refusing.configuration = {
        systemd.services.figaro.serviceConfig.ExecStartPre = [ "${futureStore}" ];
      };
    };

  testScript = ''
    sockets = ["figaro.socket", "figaro-web.socket"]
    base = None

    def prop(unit, name):
        return machine.succeed(f"systemctl show -p {name} --value {unit}").strip()

    def fig(cmd):
        return machine.succeed(f"runuser -u figaro -- env HOME=/var/lib/figaro FIGARO_RUNTIME_DIR=/run/figaro FIGARO_NO_SELF_SPAWN=1 figaro {cmd}")

    def web():
        return machine.succeed(
            "curl -s -o /dev/null -w '%{http_code}' --max-time 60 --unix-socket /run/figaro/web.sock http://endpoint/"
        ).strip()

    def switch(toplevel, unit):
        machine.succeed(f"systemd-run --unit={unit} --service-type=exec {toplevel}/bin/switch-to-configuration test")

    def switched(unit):
        machine.wait_until_fails(f"systemctl is-active {unit}", timeout=300)
        print(machine.succeed(f"journalctl -u {unit} --no-pager -o cat"))
        return prop(unit, "Result")

    with subtest("in estate mode both endpoints are sockets and the angelus starts at boot"):
        machine.wait_for_unit("figaro.service")
        for s in sockets:
            machine.succeed(f"systemctl is-active {s}")
        machine.succeed("test -S /run/figaro/angelus.sock && test -S /run/figaro/web.sock")
        assert web() != "000"
        fig("ls --json")
        base = machine.succeed("readlink -f /run/current-system").strip()

    with subtest("a switch to another build restarts the daemon behind its sockets, and calls made meanwhile are answered"):
        socket_ids = {s: prop(s, "InvocationID") for s in sockets}
        inodes = machine.succeed("stat -c %i /run/figaro/angelus.sock /run/figaro/web.sock")
        before = prop("figaro.service", "MainPID")
        switch(f"{base}/specialisation/second", "switch-second")
        machine.wait_until_succeeds("systemctl show -p ActiveState --value figaro.service | grep -qx activating", timeout=60)
        assert web() != "000"
        fig("ls --json")
        assert switched("switch-second") == "success"
        assert prop("figaro.service", "MainPID") != before
        assert "${second}" in prop("figaro.service", "ExecStart")
        for s in sockets:
            assert prop(s, "InvocationID") == socket_ids[s], f"the switch restarted {s}"
        assert machine.succeed("stat -c %i /run/figaro/angelus.sock /run/figaro/web.sock") == inodes

    with subtest("a refusing build fails the switch and answers web callers with its reason, one start per call, never a loop"):
        switch(f"{base}/specialisation/refusing", "switch-refusing")
        assert switched("switch-refusing") != "success"
        machine.wait_until_succeeds("systemctl show -p ActiveState --value figaro.service | grep -Eqx 'failed|inactive'", timeout=60)
        since = machine.succeed("date +%s").strip()
        codes = machine.succeed(
            "for i in $(seq 40); do "
            "curl -s -o /dev/null -w '%{http_code}\\n' --max-time 10 --unix-socket /run/figaro/web.sock http://endpoint/; "
            "sleep 0.5; done"
        ).split()
        machine.succeed("sleep 3")
        starts = int(machine.succeed(f"journalctl -u figaro.service --since @{since} -o cat | grep -c '^angelus: the store is not this build' || true").strip())
        print(f"codes {codes}, starts {starts}")
        assert codes == ["503"] * 40, codes
        assert 1 <= starts <= 41, starts
        for s in sockets:
            assert prop(s, "ActiveState") == "active", s
            assert prop(s, "SubState") == "listening", s
        assert prop("figaro.service", "ExecMainStatus") == "78"

    with subtest("switching back serves again once the store is put back"):
        machine.succeed("mv /var/lib/figaro/arias/schema.json.held /var/lib/figaro/arias/schema.json")
        switch(base, "switch-back")
        switched("switch-back")
        machine.wait_for_unit("figaro.service")
        fig("ls --json")
        assert web() not in ("000", "503")

    with subtest("a start that finds another angelus on the store exits 75 and is not rerun"):
        machine.succeed("systemctl stop figaro.service")
        machine.succeed("systemd-run --unit=store-holder --uid=figaro --gid=figaro ${storeHolder}")
        machine.wait_until_succeeds("test -e /var/lib/figaro/holder-ready", timeout=30)
        machine.succeed("systemctl start --no-block figaro.service")
        machine.wait_until_succeeds("systemctl show -p ActiveState --value figaro.service | grep -Eqx 'failed|inactive'", timeout=60)
        assert prop("figaro.service", "ExecMainStatus") == "75"
        restarts = prop("figaro.service", "NRestarts")
        machine.succeed("sleep 15")
        assert prop("figaro.service", "NRestarts") == restarts, "the lost start was rerun"
        assert prop("figaro.service", "ActiveState") in ("failed", "inactive")
        machine.succeed("systemctl stop store-holder")
        machine.succeed("systemctl reset-failed figaro.service")
        fig("ls --json")
  '';
}
