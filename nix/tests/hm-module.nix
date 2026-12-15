{ pkgs, self }:
let
  lib = pkgs.lib.extend (
    final: prev: {
      hm.dag.entryAfter = after: data: { inherit after data; };
      hm.dag.entryBetween = before: after: data: { inherit before after data; };
    }
  );
  stubs = {
    options.assertions = lib.mkOption {
      type = lib.types.listOf lib.types.anything;
      default = [ ];
    };
    options.xdg.dataFile = lib.mkOption {
      type = lib.types.attrsOf lib.types.anything;
      default = { };
    };
    options.xdg.dataHome = lib.mkOption {
      type = lib.types.str;
      default = "/home/u/.local/share";
    };
    options.xdg.configHome = lib.mkOption {
      type = lib.types.str;
      default = "/home/u/.config";
    };
    options.home.packages = lib.mkOption {
      type = lib.types.listOf lib.types.package;
      default = [ ];
    };
    options.home.activation = lib.mkOption {
      type = lib.types.attrsOf lib.types.anything;
      default = { };
    };
    options.home.sessionVariables = lib.mkOption {
      type = lib.types.attrsOf lib.types.anything;
      default = { };
    };
    options.systemd.user.services = lib.mkOption {
      type = lib.types.attrsOf lib.types.anything;
      default = { };
    };
    options.systemd.user.sockets = lib.mkOption {
      type = lib.types.attrsOf lib.types.anything;
      default = { };
    };
  };
  eval =
    extra:
    (lib.evalModules {
      specialArgs = { inherit pkgs; };
      modules = [
        stubs
        self.homeManagerModules.default
        { programs.figaro.enable = true; }
        extra
      ];
    }).config;
  off = eval { };
  removed =
    option:
    let
      e = eval { programs.figaro.${option} = false; };
    in
    builtins.any (a: !a.assertion && lib.hasInfix "X-SwitchMethod=restart" a.message) e.assertions;
  exe = builtins.unsafeDiscardStringContext "${
    self.packages.${pkgs.stdenv.hostPlatform.system}.figaro
  }/bin/figaro";
  fakeFigaro = pkgs.writeShellScriptBin "figaro" ''
    set -euo pipefail
    test "''${FIGARO_RUNTIME_DIR:-}" = /fixture/roles
    test "''${FIGARO_CONFIG_DIR:-}" = ${pkgs.emptyDirectory}
    test -z "''${FIGARO_CONFIG_BASE:-}"
    test "''${FIGARO_NO_SELF_SPAWN:-}" = 1
    test -z "''${FIGARO_ARIA:-}"
    test -z "''${FIGARO_TROUPE:-}"
    test "$1" = form
    test "$2" = apply
    test "$3" = --manifest
    manifest=$4
    shift 4
    check=false
    for arg in "$@"; do
      case "$arg" in
        --check) check=true ;;
        *) exit 3 ;;
      esac
    done
    printf 'check=%s\n' "$check"
    cat "$manifest"
  '';
  rolesModule = {
    programs.figaro = {
      package = fakeFigaro;
      outfits.fixture.charter.purpose = "Fixture purpose";
      roleApplicationRuntimeDir = "/fixture/roles";
      roleApplications = {
        preview = {
          roleId = "@11111111111111111111111111111111";
          outfits = [ "fixture" ];
          managed = [ "charter" ];
        };
        reviewed = {
          roleId = "@22222222222222222222222222222222";
          outfits = [ "fixture" ];
          managed = [ "charter" ];
          mode = "apply";
        };
      };
      applyRolesOnSwitch = true;
    };
  };
  roles = eval rolesModule;
  shortId = builtins.tryEval (
    builtins.deepSeq
      (eval {
        programs.figaro.roleApplications.short = {
          roleId = "@1111111111";
          outfits = [ "fixture" ];
          managed = [ "charter" ];
        };
      }).programs.figaro.roleApplications
      true
  );
  rolesPackage = lib.findFirst (p: (p.name or "") == "figaro-apply-roles") null roles.home.packages;
  dressed = eval {
    programs.figaro.outfits.fixture.charter.purpose = "Fixture purpose";
  };
  dressedUnit = eval {
    programs.figaro.outfits.fixture.charter.purpose = "Fixture purpose";
    programs.figaro.daemon.enable = true;
  };
  unit = eval {
    programs.figaro.daemon = {
      enable = true;
      path = [ pkgs.git ];
      pathExtra = [ "/usr/bin" ];
      environment.GREETING = "hello world";
      environmentFile = "%h/.config/figaro/daemon.env";
      sshAuthSock = "%t/fleet-ssh-agent.sock";
      memoryMax = "6G";
      wants = [ "fleet-ssh-agent.service" ];
    };
  };
  svc = unit.systemd.user.services.figaro;
  env = svc.Service.Environment;
  web = eval {
    programs.figaro.daemon = {
      enable = true;
      webSocket = "%t/figaro/web.sock";
    };
  };
  webSvc = web.systemd.user.services.figaro;
  webSock = web.systemd.user.sockets.figaro-web;
  webWithoutSockets = eval {
    programs.figaro.daemon = {
      enable = true;
      socketActivation = false;
      webSocket = "%t/figaro/web.sock";
    };
  };
  bare = eval {
    programs.figaro.daemon = {
      enable = true;
      socketActivation = false;
    };
  };
  checks = [
    {
      ok = !(off.systemd.user.services ? figaro) && !(off.systemd.user.sockets ? figaro) && !(off.home.sessionVariables ? FIGARO_NO_SELF_SPAWN);
      why = "no daemon unit and no self-spawn refusal unless daemon.enable";
    }
    {
      ok =
        svc.Service.ExecStart == "${exe} --angelus"
        && svc.Service.Type == "notify"
        && svc.Service.TimeoutStartSec == "60s"
        && svc.Service.WatchdogSec == "60s"
        && svc.Service.WatchdogSignal == "SIGQUIT"
        && svc.Service.Restart == "on-failure"
        && svc.Service.RestartSec == 5
        && svc.Service.RestartSteps == 6
        && svc.Service.RestartMaxDelaySec == "5min"
        && svc.Service.RestartPreventExitStatus == "75 78"
        && svc.Service.KillMode == "mixed"
        && svc.Service.TimeoutStopSec == 80
        && svc.Service.OOMPolicy == "continue"
        && svc.Install.WantedBy == [ "default.target" ];
      why = "the unit runs the angelus as Spain's does: ready when it serves, stopped by a watchdog when it wedges, restarted on failure with a growing delay, but not after a refused start";
    }
    {
      ok =
        builtins.elem "\"FIGARO_NO_SELF_SPAWN=1\"" env
        && builtins.elem "\"FIGARO_RUNTIME_DIR=%t/figaro\"" env
        && unit.home.sessionVariables.FIGARO_NO_SELF_SPAWN == "1";
      why = "the unit and every session refuse to self-spawn, and the unit binds the runtime directory a user's CLI resolves";
    }
    {
      ok = builtins.elem "\"PATH=${pkgs.git}/bin:%h/.nix-profile/bin:%h/.local/bin:/usr/bin\"" env;
      why = "the PATH is the declared packages, then the profile, then ~/.local/bin, then the extras";
    }
    {
      ok =
        builtins.elem "\"SSH_AUTH_SOCK=%t/fleet-ssh-agent.sock\"" env
        && builtins.elem "\"GREETING=hello world\"" env;
      why = "specifiers pass through unescaped and values with spaces stay one assignment";
    }
    {
      ok = svc.Service.EnvironmentFile == "-%h/.config/figaro/daemon.env" && svc.Service.MemoryMax == "6G";
      why = "secrets come from a file that may be missing, never from the store";
    }
    {
      ok =
        svc.Unit.Wants == [ "fleet-ssh-agent.service" ]
        && svc.Unit.After == [
          "figaro.socket"
          "fleet-ssh-agent.service"
        ]
        && svc.Unit.Requires == [ "figaro.socket" ]
        && svc.Service.Sockets == "figaro.socket";
      why = "declared dependencies are wanted and ordered before the daemon, behind its socket";
    }
    {
      ok = svc.Unit.X-SwitchMethod == "restart" && unit.systemd.user.sockets.figaro.Unit.X-SwitchMethod == "keep-old";
      why = "a switch that changes the build restarts the daemon and keeps its socket, so callers queue across it";
    }
    {
      ok =
        unit.systemd.user.sockets.figaro.Socket.ListenStream == "%t/figaro/angelus.sock"
        && unit.systemd.user.sockets.figaro.Socket.SocketMode == "0600"
        && unit.systemd.user.sockets.figaro.Socket.FileDescriptorName == "angelus";
      why = "the socket holds the endpoint the CLI dials, for its owner only";
    }
    {
      ok =
        !(bare.systemd.user.sockets ? figaro)
        && !(bare.systemd.user.services.figaro.Service ? Sockets)
        && bare.systemd.user.services.figaro.Unit.Requires == [ ];
      why = "without socket activation the daemon binds its own endpoint";
    }
    {
      ok =
        !(unit.systemd.user.sockets ? figaro-web)
        && webSock.Socket.ListenStream == "%t/figaro/web.sock"
        && webSock.Socket.FileDescriptorName == "web"
        && webSock.Socket.Service == "figaro.service"
        && webSock.Unit.X-SwitchMethod == "keep-old"
        && webSock.Install.WantedBy == [ "sockets.target" ];
      why = "webSocket puts the web endpoint in figaro-web.socket, which activates figaro.service under the name the daemon takes, and a switch keeps it";
    }
    {
      ok =
        webSvc.Service.Sockets == "figaro.socket figaro-web.socket"
        && webSvc.Unit.Requires == [ "figaro.socket" "figaro-web.socket" ]
        && webSvc.Unit.After == [ "figaro.socket" "figaro-web.socket" ];
      why = "the daemon is handed both endpoints and starts behind both sockets";
    }
    {
      ok = builtins.any (a: !a.assertion) webWithoutSockets.assertions;
      why = "a web socket without socket activation is refused";
    }
    {
      ok = !(unit.home.activation ? figaroRestartOnSwitch);
      why = "no activation step restarts the daemon; the unit's switch method does";
    }
    {
      ok =
        (
          let
            e = dressed.xdg.dataFile."figaro/base".source.entries;
          in
          if builtins.isList e then builtins.any (x: x.name == "outfits/fixture.toml") e else e ? "outfits/fixture.toml"
        );
      why = "a declared outfit lands in the config base";
    }
    {
      ok = removed "restartOnSwitch" && removed "restartWait";
      why = "setting a removed restart option fails evaluation and names what replaced it";
    }
    {
      ok =
        !(off.home.sessionVariables ? FIGARO_CONFIG_BASE)
        && !(off.home.sessionVariables ? FIGARO_CONFIG_DIR)
        && !(off.xdg.dataFile ? "figaro/base");
      why = "with no declared outfits and no base a session gets nothing new";
    }
    {
      ok =
        dressed.home.sessionVariables.FIGARO_CONFIG_BASE == "/home/u/.local/share/figaro/base"
        && dressed.home.sessionVariables.FIGARO_CONFIG_DIR == "/home/u/.config/figaro";
      why = "with declared outfits a session gets the base and the overlay together, since a base without FIGARO_CONFIG_DIR is read-only house mode";
    }
    {
      ok =
        builtins.elem "\"FIGARO_CONFIG_DIR=/home/u/.config/figaro\"" env
        && !(builtins.any (lib.hasPrefix "\"FIGARO_CONFIG_BASE=") env);
      why = "with no declared outfits the unit names its overlay and no base";
    }
    {
      ok =
        builtins.elem "\"FIGARO_CONFIG_BASE=/home/u/.local/share/figaro/base\"" dressedUnit.systemd.user.services.figaro.Service.Environment
        && builtins.elem "\"FIGARO_CONFIG_DIR=/home/u/.config/figaro\"" dressedUnit.systemd.user.services.figaro.Service.Environment
        && dressedUnit.systemd.user.services.figaro.Unit.X-SwitchMethod == "restart"
        && dressedUnit.home.sessionVariables.FIGARO_CONFIG_DIR == "/home/u/.config/figaro";
      why = "with declared outfits the unit carries the base and the overlay and restarts on a switch, so the switch that moves outfits into the base restarts the daemon into them";
    }
    {
      ok =
        off.home.activation.figaroConfigOverlay.after == [ "writeBoundary" ]
        && off.home.activation.figaroConfigOverlay.before == [ "reloadSystemd" ]
        && lib.hasInfix "mkdir -p -m 700 /home/u/.config/figaro" off.home.activation.figaroConfigOverlay.data;
      why = "the overlay directory the daemon is told to read exists for a user who never wrote config";
    }
    {
      ok = off.programs.figaro.roleApplications == { } && !(off.home.activation ? figaroApplyRoles);
      why = "existing consumers get no role application by default";
    }
    {
      ok = roles.programs.figaro.roleApplications.preview.mode == "check";
      why = "declaring a role defaults to check, not apply";
    }
    {
      ok = rolesPackage != null && roles.xdg.dataFile ? "figaro/base";
      why = "declared outfits and their application command are installed";
    }
    {
      ok =
        roles.home.activation.figaroApplyRoles.after == [
          "linkGeneration"
          "reloadSystemd"
        ];
      why = "roles are applied after the switch has restarted the daemon, so the new build answers";
    }
    {
      ok = !shortId.success;
      why = "a role id that is neither 8 nor 32 hex digits is refused at evaluation";
    }
    {
      ok = lib.all (a: a.assertion) roles.assertions;
      why = "the declared role application satisfies the module's assertions";
    }
    {
      ok = builtins.elem self.packages.${pkgs.stdenv.hostPlatform.system}.figaro off.home.packages;
      why = "enable installs the package";
    }
  ];
  failed = builtins.filter (c: !c.ok) checks;
in
pkgs.runCommand "figaro-hm-module"
  { }
  (
    if failed == [ ] then
      ''
        export FIGARO_ARIA=fixture-caller
        export FIGARO_TROUPE=must-not-be-forwarded
        ${rolesPackage}/bin/figaro-apply-roles > actual
        head -n1 actual | grep -qx 'check=false'
        ${rolesPackage}/bin/figaro-apply-roles --check > checked
        head -n1 checked | grep -qx 'check=true'
        tail -n +2 actual > manifest.toml
        ${pkgs.remarshal}/bin/toml2json manifest.toml > manifest.json
        ${pkgs.jq}/bin/jq -e '
          .roles == {
            preview: {id: "@11111111111111111111111111111111", outfits: ["fixture"], managed: ["charter"], mode: "check"},
            reviewed: {id: "@22222222222222222222222222222222", outfits: ["fixture"], managed: ["charter"], mode: "apply"}
          }' manifest.json > /dev/null
        ${rolesPackage}/bin/figaro-apply-roles --help > help
        grep -q '^Usage:' help
        if ${rolesPackage}/bin/figaro-apply-roles unexpected > unexpected 2>/dev/null; then
          echo 'unexpected application arguments were accepted' >&2
          exit 1
        fi
        touch $out
      ''
    else
      ''
        echo "${lib.concatMapStringsSep "\n" (c: "FAIL: " + c.why) failed}" >&2
        exit 1
      ''
  )
