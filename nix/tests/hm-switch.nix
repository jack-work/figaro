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
  name = "figaro-hm-switch";

  nodes.machine =
    { lib, ... }:
    {
      imports = [ "${pkgs.home-manager.src}/nixos" ];
      users.users.alice = {
        isNormalUser = true;
        uid = 1000;
        linger = true;
      };
      environment.systemPackages = [ pkgs.curl ];
      home-manager.useGlobalPkgs = true;
      home-manager.useUserPackages = true;
      home-manager.users.alice = {
        imports = [ self.homeManagerModules.default ];
        home.stateVersion = "24.11";
        systemd.user.startServices = "sd-switch";
        programs.figaro = {
          enable = true;
          daemon.enable = true;
        };
        xdg.configFile."figaro/config.toml".text = ''
          [endpoint.web]
          path = "/run/user/1000/figaro/web.sock"
          authn = "upstream"

          [authz.upstream]
          issuer = "https://auth.test"
        '';
      };
      specialisation.web.configuration.home-manager.users.alice.programs.figaro.daemon.webSocket =
        "%t/figaro/web.sock";
      specialisation.second.configuration.home-manager.users.alice = {
        programs.figaro.package = lib.mkForce second;
        programs.figaro.daemon.webSocket = "%t/figaro/web.sock";
        systemd.user.services.figaro.Service.ExecStartPre = "${pkgs.coreutils}/bin/sleep 5";
      };
    };

  testScript = ''
    import shlex

    def alice(cmd):
        return machine.succeed("su -l alice -c " + shlex.quote("export XDG_RUNTIME_DIR=/run/user/1000; " + cmd))

    def prop(unit, name):
        return alice(f"systemctl --user show -p {name} --value {unit}").strip()

    def web():
        return machine.succeed(
            "curl -s -o /dev/null -w '%{http_code}' --max-time 60 --unix-socket /run/user/1000/figaro/web.sock http://endpoint/"
        ).strip()

    def switch(spec, unit):
        machine.succeed(f"systemd-run --unit={unit} --service-type=exec {base}/specialisation/{spec}/bin/switch-to-configuration test")

    def switched(unit):
        machine.wait_until_fails(f"systemctl is-active {unit}", timeout=300)
        print(machine.succeed(f"journalctl -u {unit} -u home-manager-alice.service --no-pager -o cat | tail -60"))
        return machine.succeed(f"systemctl show -p Result --value {unit}").strip()

    machine.wait_for_unit("multi-user.target")
    machine.wait_for_unit("home-manager-alice.service")
    machine.wait_until_succeeds("su -l alice -c 'export XDG_RUNTIME_DIR=/run/user/1000; systemctl --user is-active figaro.service'", timeout=300)
    machine.wait_until_succeeds("test -S /run/user/1000/figaro/web.sock", timeout=60)
    base = machine.succeed("readlink -f /run/current-system").strip()

    with subtest("without webSocket the daemon binds the web endpoint itself"):
        assert web() != "000"
        alice("! systemctl --user cat figaro-web.socket >/dev/null 2>&1")

    with subtest("a switch that adds webSocket hands the web endpoint to figaro-web.socket, and it survives the daemon"):
        switch("web", "switch-web")
        assert switched("switch-web") == "success"
        alice("systemctl --user is-active figaro-web.socket")
        alice("systemctl --user is-active figaro.service")
        machine.succeed("test -S /run/user/1000/figaro/web.sock")
        assert web() != "000"
        alice("systemctl --user stop figaro.service")
        machine.succeed("test -S /run/user/1000/figaro/web.sock")
        assert web() != "000"
        alice("systemctl --user is-active figaro.service")

    with subtest("a switch to another build restarts figaro.service behind its sockets, and calls made meanwhile are answered"):
        sockets = {s: prop(s, "InvocationID") for s in ("figaro.socket", "figaro-web.socket")}
        before = prop("figaro.service", "MainPID")
        switch("second", "switch-second")
        machine.wait_until_succeeds(
            "su -l alice -c 'export XDG_RUNTIME_DIR=/run/user/1000; systemctl --user show -p ActiveState --value figaro.service' | grep -qx activating",
            timeout=120,
        )
        assert web() != "000"
        alice("figaro ls --json >/dev/null")
        assert switched("switch-second") == "success"
        assert prop("figaro.service", "MainPID") != before
        assert "${second}" in prop("figaro.service", "ExecStart")
        for s, inv in sockets.items():
            assert prop(s, "InvocationID") == inv, f"the switch restarted {s}"
  '';
}
