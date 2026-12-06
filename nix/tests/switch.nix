{ pkgs, self }:
let
  figaro = self.packages.${pkgs.stdenv.hostPlatform.system}.figaro;
  second = pkgs.symlinkJoin {
    name = "figaro-second-build";
    paths = [ figaro ];
    meta.mainProgram = "figaro";
  };
  # Stands in for a build whose migration is refused (L3): it answers every
  # connection queued on every inherited socket, the web door with a 503,
  # and exits 78.
  refusing = pkgs.writeTextFile {
    name = "figaro-refusing-build";
    destination = "/bin/figaro";
    executable = true;
    meta.mainProgram = "figaro";
    text = ''
      #!${pkgs.python3}/bin/python3
      import os
      import socket
      import sys

      names = os.environ.get("LISTEN_FDNAMES", "").split(":")
      answered = []
      for i in range(int(os.environ.get("LISTEN_FDS", "0"))):
          name = names[i] if i < len(names) else ""
          ln = socket.socket(fileno=3 + i)
          ln.setblocking(False)
          while True:
              try:
                  conn, _ = ln.accept()
              except BlockingIOError:
                  break
              conn.setblocking(True)
              conn.settimeout(2)
              if name == "web":
                  try:
                      conn.recv(65536)
                  except OSError:
                      pass
                  body = b"refused: the fixture's store step failed\n"
                  conn.sendall(b"HTTP/1.1 503 Service Unavailable\r\nContent-Length: %d\r\nConnection: close\r\n\r\n" % len(body) + body)
              conn.close()
              answered.append(name)
      print(f"refusing start: answered {answered}", file=sys.stderr, flush=True)
      sys.exit(78)
    '';
  };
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
          door.web = {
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
        services.figaro.package = lib.mkForce refusing;
        # RestartPreventExitStatus is L3's line in the module; until it lands
        # the fixture sets it.
        systemd.services.figaro.serviceConfig.RestartPreventExitStatus = 78;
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
            "curl -s -o /dev/null -w '%{http_code}' --max-time 60 --unix-socket /run/figaro/web.sock http://door/"
        ).strip()

    def switch(toplevel, unit):
        machine.succeed(f"systemd-run --unit={unit} --service-type=exec {toplevel}/bin/switch-to-configuration test")

    def switched(unit):
        machine.wait_until_fails(f"systemctl is-active {unit}", timeout=300)
        print(machine.succeed(f"journalctl -u {unit} --no-pager -o cat"))
        return prop(unit, "Result")

    with subtest("in estate mode both doors are sockets and the angelus starts at boot"):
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

    with subtest("a refusing build answers web callers with its reason, one start per call, never a loop"):
        switch(f"{base}/specialisation/refusing", "switch-refusing")
        switched("switch-refusing")
        machine.wait_until_succeeds("systemctl show -p ActiveState --value figaro.service | grep -Eqx 'failed|inactive'", timeout=60)
        since = machine.succeed("date +%s").strip()
        codes = machine.succeed(
            "for i in $(seq 40); do "
            "curl -s -o /dev/null -w '%{http_code}\\n' --max-time 10 --unix-socket /run/figaro/web.sock http://door/; "
            "sleep 0.5; done"
        ).split()
        machine.succeed("sleep 3")
        starts = int(machine.succeed(f"journalctl -u figaro.service --since @{since} -o cat | grep -c 'refusing start' || true").strip())
        print(f"codes {codes}, starts {starts}")
        assert codes == ["503"] * 40, codes
        assert 1 <= starts <= 41, starts
        for s in sockets:
            assert prop(s, "ActiveState") == "active", s
            assert prop(s, "SubState") == "listening", s
        assert prop("figaro.service", "ExecMainStatus") == "78"

    with subtest("switching back serves again"):
        switch(base, "switch-back")
        switched("switch-back")
        machine.wait_for_unit("figaro.service")
        fig("ls --json")
        assert web() not in ("000", "503")
  '';
}
