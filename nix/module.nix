{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.figaro;
  inherit (lib) mkOption types;
  toml = pkgs.formats.toml { };
  endpointUsers = lib.unique (lib.optional (cfg.owner != null) cfg.owner ++ cfg.users);
  uidOf = u: config.users.users.${u}.uid;
  principalOf = u: "user:${toString (uidOf u)}";
  endpointGroup = if endpointUsers != [ ] then "figaro-endpoint" else cfg.user;
  runtimeMode = if endpointUsers != [ ] then "0751" else "0750";
  webEndpoint = cfg.settings.endpoint.web or { };
  webSocket = if cfg.socketActivation then webEndpoint.path or null else null;
  sockets = lib.optionals cfg.socketActivation (
    [ "figaro.socket" ] ++ lib.optional (webSocket != null) "figaro-web.socket"
  );
  hostCredentials = lib.filterAttrs (_: src: src != "") cfg.credentials;
  credentialRelay = "/run/figaro-credentials";
  valetBox = u: "valet-${u}";
  boxesWithRetiredKeys = lib.attrNames (
    lib.filterAttrs (_: b: b ? door || b ? host_door) (cfg.settings.sandbox.boxes or { })
  );
  valetEndpoint = u: "${cfg.runtimeDir}/boxes/${valetBox u}/endpoint.sock";
  valetGroup = u: "figaro-valet-${u}";
  importStore = pkgs.writeShellApplication {
    name = "figaro-import-store";
    runtimeInputs = [
      cfg.package
      pkgs.coreutils
      pkgs.util-linux
    ];
    text = ''
      src=${lib.escapeShellArg (toString cfg.importFrom)}
      dst=${lib.escapeShellArg cfg.stateDir}
      if [ -e "$dst/arias" ]; then
        exit 0
      fi
      if [ ! -d "$src/arias" ]; then
        echo "figaro import: no store at $src/arias; set services.figaro.importFrom = null to start with an empty one" >&2
        exit 1
      fi
      work=$(mktemp -d)
      trap 'rm -rf "$work" "$dst/arias.import"' EXIT
      export HOME="$work" XDG_STATE_HOME="$work" FIGARO_STATE_DIR="$work" FIGARO_CONFIG_DIR="$work" FIGARO_CONFIG_BASE="" FIGARO_NO_SELF_SPAWN=1
      rm -rf "$dst/arias.import"
      snapshot=(figaro doctor snapshot --from "$src/arias" --arias 0 --max-mb 0 "$dst/arias.import")
      rc=0
      if [ -e "$src/.daemon.lock" ]; then
        flock --nonblock --conflict-exit-code 75 "$src/.daemon.lock" "''${snapshot[@]}" || rc=$?
      else
        "''${snapshot[@]}" || rc=$?
      fi
      if [ "$rc" = 75 ]; then
        echo "figaro import: a home-mode angelus holds $src; stop it (figaro rest, as its user) and the next start imports" >&2
        exit 1
      fi
      if [ "$rc" != 0 ]; then
        exit "$rc"
      fi
      for f in spool successions.json; do
        if [ -e "$src/$f" ] && [ ! -e "$dst/$f" ]; then
          cp -a --reflink=auto "$src/$f" "$dst/$f"
          chown -R ${cfg.user}:${cfg.user} "$dst/$f"
        fi
      done
      chown -R ${cfg.user}:${cfg.user} "$dst/arias.import"
      mv "$dst/arias.import" "$dst/arias"
      printf '%s %s\n' "$src" "$(date -Is)" > "$dst/imported-from"
      chown ${cfg.user}:${cfg.user} "$dst/imported-from"
      echo "figaro import: $src/arias is now $dst/arias; $src is left as it was"
    '';
  };
  configDir = pkgs.linkFarm "figaro-config" (
    lib.optional (cfg.settings != { }) {
      name = "config.toml";
      path = toml.generate "config.toml" cfg.settings;
    }
    ++ lib.mapAttrsToList (name: spec: {
      name = "providers/${name}.toml";
      path = toml.generate "${name}.toml" spec;
    }) cfg.providers
    ++ lib.mapAttrsToList (name: spec: {
      name = "outfits/${name}.toml";
      path = toml.generate "${name}.toml" spec;
    }) cfg.outfits
  );
in
{
  imports = [ ./valet.nix ];

  options.services.figaro = {
    enable = lib.mkEnableOption ''
      the figaro angelus as a system service. A switch that changes the
      package restarts the unit through systemd, as the home-manager
      module's figaro.service is restarted by its switch'';

    package = mkOption {
      type = types.package;
      description = "The figaro package.";
    };

    user = mkOption {
      type = types.str;
      default = "figaro";
    };

    uid = mkOption {
      type = types.int;
      default = 2001;
      description = "Pinned so the store's ownership survives a rebuild and a host can map it.";
    };

    gid = mkOption {
      type = types.int;
      default = 2001;
    };

    stateDir = mkOption {
      type = types.str;
      default = "/var/lib/figaro";
      description = "The store, and HOME for the service user.";
    };

    runtimeDir = mkOption {
      type = types.str;
      default = "/run/figaro";
      description = "Where the angelus binds its sockets.";
    };

    mode = mkOption {
      type = types.enum [
        "house"
        "estate"
      ];
      default = if endpointUsers != [ ] then "house" else "estate";
      defaultText = lib.literalExpression ''if owner or users name a person then "house" else "estate"'';
      description = ''
        house: a person's machine. The angelus runs as `user`, the person
        named by `owner` owns it, the people in `users` reach its CLI endpoint,
        and the CLI never starts a daemon of its own. estate: a server with
        no person's files in play. In both, tools run only in boxes unless
        `localTools` is set, since a tool run as the daemon's uid can rewrite
        every figaro's store.

        Moving a host from home mode to house mode breaks: the store moves
        (see `importFrom`), ~/.config/figaro is no longer read (config is
        rendered here), a figaro on `local` or naming no sandbox is refused
        when it opens until `system.sandbox` names a box, and the daemon's
        own uid holds nothing at its endpoints.
      '';
    };

    owner = mkOption {
      type = types.nullOr types.str;
      default = null;
      example = "gluck";
      description = ''
        The user who owns this daemon, rendered as `[authz] owner =
        "user:<uid>"`: the default policy gives him every verb, and the
        operator paths (managed fan-out, studying a figaro) are his. He
        reaches the CLI endpoint like every user in `users`. Required in house
        mode; null in estate mode keeps the daemon's own uid as the owner.
      '';
    };

    users = mkOption {
      type = types.listOf types.str;
      default = [ ];
      example = [ "alice" ];
      description = ''
        Users, besides the owner, who may reach the CLI endpoint: put in group
        figaro-endpoint and admitted by peer credentials as `user:<uid>`, holding
        what the policy gives them (the default policy gives them nothing).
        Each needs a pinned `users.users.<name>.uid`.
      '';
    };

    importFrom = mkOption {
      type = types.nullOr types.str;
      default = null;
      example = "/home/gluck/.local/state/figaro";
      description = ''
        A home-mode state directory whose store is copied into `stateDir`
        before the angelus first starts, once: only while `stateDir` holds
        no store. The copy runs as root and is chowned to `user`; spool and
        successions.json come with it, never hush, oauth or troupe keys.
        While a home-mode angelus holds that store the start is refused, and
        the next start after `figaro rest` imports; so that start is the
        first call's, not the boot's and its retry backoff. The source is left as it
        was, so home mode is the way back; delete it once house mode is
        settled. A missing source fails the start: set this to null to begin
        with an empty store.
      '';
    };

    valet.users = mkOption {
      type = types.listOf types.str;
      default = [ ];
      example = [ "gluck" ];
      description = ''
        House mode: people whose figaros' tools run as them, fenced, in their
        own valet (services.figaro-valet). Each gets a box valet-<user> with
        figaro_claim = "required" and an endpoint under runtimeDir/boxes that only
        his valet can reach (group figaro-valet-<user>), and linger, so the
        valet answers while he is logged out. A figaro the owner mints naming
        no sandbox runs in his valet ([sandbox] default). Estate mode has no
        valet.
      '';
    };

    localTools = mkOption {
      type = types.bool;
      default = false;
      description = ''
        Run the tools of a figaro whose system.sandbox is local, or unset, as
        the daemon's own uid. False renders `[sandbox] local_tools = false`
        and such a figaro is refused when it opens, with a message naming
        the way out.
      '';
    };

    socketActivation = mkOption {
      type = types.bool;
      default = true;
      description = ''
        Let systemd hold the CLI endpoint, `''${runtimeDir}/angelus.sock`, in
        figaro.socket, and the web endpoint, `settings.endpoint.web.path` when set,
        in figaro-web.socket. The angelus still starts at boot. A call made
        while the service restarts or is stopped waits in the socket's queue
        and is answered by the daemon that comes up; stopping the service
        leaves the sockets in place, and a switch restarts the service
        without touching them. Admission stays the daemon's: every
        connection is still judged by peer credentials and policy. False
        binds the sockets in the daemon, and a call during a restart is
        refused.

        A daemon that cannot start never fails the socket. One that refuses
        the store answers every waiting call with the reason and is not
        restarted; the next call starts it again and is refused at once.
        Any other failure is retried in the background with a backoff
        growing to five minutes, and fixing the cause is enough to bring the
        endpoint back.
      '';
    };

    socketMode = mkOption {
      type = types.str;
      default = if endpointUsers != [ ] then "0660" else "0600";
      defaultText = lib.literalExpression ''if owner or users name a person then "0660" else "0600"'';
      example = "0660";
      description = "Mode of the CLI endpoint when figaro.socket holds it; its group is figaro-endpoint when owner or users name a person, else the service user's group.";
    };

    settings = mkOption {
      type = toml.type;
      default = { };
      description = "config.toml, rendered into a read-only config directory.";
    };

    providers = mkOption {
      type = types.attrsOf toml.type;
      default = { };
      description = "Declared providers, rendered as providers/<name>.toml. Never put a key here; use credentials.";
    };

    outfits = mkOption {
      type = types.attrsOf toml.type;
      default = { };
      example = { guest = { system = { ttl = "24h"; keepalive = "24h"; }; }; };
      description = "Declared outfits, rendered as outfits/<name>.toml; `figaro new -O <name>` dresses with one.";
    };

    credentials = mkOption {
      type = types.attrsOf types.str;
      default = { };
      example = { anthropic = ""; };
      description = ''
        Credential id -> source. An empty source imports a system credential
        of that id (what a container receives from systemd-nspawn
        --load-credential); otherwise it is a host path. The path is trusted
        configuration: root reads it, following symlinks, at every start and
        copies it in plaintext into a root-only directory under /run for as
        long as the unit runs. Ids are letters, digits, dot, dash and
        underscore, and do not start with a dot or dash.
        figaro reads a provider's key from $CREDENTIALS_DIRECTORY/<provider>.
        A host path that is missing or unreadable at start leaves the
        credential empty instead of failing the unit: the provider naming it
        refuses each request as not provisioned, and every other provider
        keeps working. Restart the unit once the file exists.
      '';
    };

    toolPackages = mkOption {
      type = types.listOf types.package;
      default = with pkgs; [
        bash
        coreutils
        findutils
        gnugrep
        gnused
        git
      ];
      description = "On PATH for the angelus and therefore for every tool call.";
    };

    memoryMax = mkOption {
      type = types.nullOr types.str;
      default = null;
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = lib.all (id: builtins.match "[A-Za-z0-9_][A-Za-z0-9._-]*" id != null) (lib.attrNames cfg.credentials);
        message = "services.figaro.credentials ids are letters, digits, dot, dash and underscore, not starting with a dot or dash: they name files under the credential directories.";
      }
      {
        assertion = cfg.mode != "house" || cfg.owner != null;
        message = "services.figaro.mode = \"house\" needs services.figaro.owner: the daemon runs as ${cfg.user}, which is not a person.";
      }
      {
        assertion = !(cfg.settings ? door);
        message = "services.figaro.settings.door is now settings.endpoint (endpoint.web, endpoint.tls, endpoint.outbox_budget_mib, endpoint.edge_follow_max_age): figaro 0.104 refuses the old table.";
      }
      {
        assertion = boxesWithRetiredKeys == [ ];
        message = "services.figaro.settings.sandbox.boxes (${lib.concatStringsSep ", " boxesWithRetiredKeys}): door and host_door are now endpoint and host_endpoint; figaro 0.104 refuses the old keys.";
      }
      {
        assertion = endpointUsers == [ ] || cfg.socketActivation;
        message = "services.figaro.owner and users reach the CLI endpoint through figaro.socket, which sets its group and mode: set services.figaro.socketActivation = true.";
      }
    ]
    ++ lib.optional (cfg.valet.users != [ ]) {
      assertion = cfg.mode == "house";
      message = "services.figaro.valet.users: estate mode has no person's files in play, so it runs no valet; tools there run in boxes.";
    }
    ++ map (u: {
      assertion = uidOf u != null;
      message = "services.figaro: ${u} reaches the CLI endpoint as user:<uid>, so users.users.${u}.uid must be pinned.";
    }) endpointUsers;

    users.users = lib.mkMerge [
      {
        ${cfg.user} = {
          isSystemUser = true;
          uid = cfg.uid;
          group = cfg.user;
          home = cfg.stateDir;
        };
      }
      (lib.genAttrs endpointUsers (_: {
        extraGroups = [ "figaro-endpoint" ];
      }))
      (lib.genAttrs cfg.valet.users (_: {
        linger = lib.mkDefault true;
      }))
    ];
    users.groups = {
      ${cfg.user}.gid = cfg.gid;
    }
    // lib.optionalAttrs (endpointUsers != [ ]) { figaro-endpoint = { }; }
    // lib.listToAttrs (map (u: lib.nameValuePair (valetGroup u) { members = [ u ]; }) cfg.valet.users);

    services.figaro-valet = lib.mkMerge [
      { package = lib.mkDefault cfg.package; }
      (lib.mkIf (cfg.valet.users != [ ]) {
        inherit (cfg.valet) users;
        endpoint = lib.mkDefault "${cfg.runtimeDir}/boxes/valet-%u/endpoint.sock";
      })
    ];

    services.figaro.settings = lib.mkMerge [
      { sandbox.local_tools = lib.mkDefault cfg.localTools; }
      (lib.mkIf (cfg.owner != null) { authz.owner = lib.mkDefault (principalOf cfg.owner); })
      (lib.mkIf (endpointUsers != [ ]) {
        authz.peercred.uids = lib.listToAttrs (map (u: lib.nameValuePair (toString (uidOf u)) (principalOf u)) endpointUsers);
      })
      (lib.mkIf (cfg.valet.users != [ ]) {
        sandbox.boxes = lib.listToAttrs (map (u: lib.nameValuePair (valetBox u) {
          exec = "/run/figaro-valet/${u}/exec.sock";
          endpoint = valetEndpoint u;
          outfits = lib.mkDefault [ "*" ];
          providers = lib.mkDefault [ "*" ];
          figaro_claim = "required";
        }) cfg.valet.users);
      })
      (lib.mkIf (cfg.owner != null && builtins.elem cfg.owner cfg.valet.users) {
        sandbox.default = lib.mkDefault (valetBox cfg.owner);
      })
    ];

    systemd.tmpfiles.rules = [ "d ${cfg.stateDir} 0700 ${cfg.user} ${cfg.user} -" ]
      ++ lib.optionals cfg.socketActivation [
        "d ${cfg.runtimeDir} ${runtimeMode} ${cfg.user} ${cfg.user} -"
        "z ${cfg.runtimeDir}/angelus.sock ${cfg.socketMode} ${cfg.user} ${endpointGroup} -"
      ]
      ++ lib.optional (cfg.valet.users != [ ]) "d ${cfg.runtimeDir}/boxes 0751 ${cfg.user} ${cfg.user} -"
      ++ map (u: "d ${cfg.runtimeDir}/boxes/${valetBox u} 2750 ${cfg.user} ${valetGroup u} -") cfg.valet.users;

    systemd.sockets.figaro = lib.mkIf cfg.socketActivation {
      description = "figaro angelus CLI endpoint";
      wantedBy = [ "sockets.target" ];
      listenStreams = [ "${cfg.runtimeDir}/angelus.sock" ];
      socketConfig = {
        FileDescriptorName = "angelus";
        SocketUser = cfg.user;
        SocketGroup = endpointGroup;
        SocketMode = cfg.socketMode;
        DirectoryMode = runtimeMode;
        RemoveOnStop = true;
        TriggerLimitIntervalSec = 0;
        PollLimitIntervalSec = "10s";
        PollLimitBurst = 3;
      };
    };

    systemd.sockets.figaro-web = lib.mkIf (webSocket != null) {
      description = "figaro angelus web endpoint";
      wantedBy = [ "sockets.target" ];
      listenStreams = [ webSocket ];
      socketConfig = {
        FileDescriptorName = "web";
        Service = "figaro.service";
        SocketUser = cfg.user;
        SocketGroup = cfg.user;
        SocketMode = webEndpoint.mode or "0660";
        DirectoryMode = runtimeMode;
        RemoveOnStop = true;
        TriggerLimitIntervalSec = 0;
        PollLimitIntervalSec = "10s";
        PollLimitBurst = 3;
      };
    };

    systemd.services.figaro-credentials = lib.mkIf (hostCredentials != { }) {
      description = "figaro's host credentials, empty where the file is missing";
      partOf = [ "figaro.service" ];
      serviceConfig = {
        Type = "oneshot";
        RemainAfterExit = true;
        RuntimeDirectory = lib.removePrefix "/run/" credentialRelay;
        RuntimeDirectoryMode = "0700";
        UMask = "0077";
      };
      script = lib.concatStrings (
        lib.mapAttrsToList (id: src: ''
          if [ -f ${lib.escapeShellArg src} ] && [ -r ${lib.escapeShellArg src} ]; then
            install -m 0400 ${lib.escapeShellArg src} ${lib.escapeShellArg "${credentialRelay}/${id}"}
          else
            echo ${lib.escapeShellArg "figaro: credential ${id} has no readable file at ${src}; passing it empty"} >&2
            install -m 0400 /dev/null ${lib.escapeShellArg "${credentialRelay}/${id}"}
          fi
        '') hostCredentials
      );
    };

    systemd.services.figaro = {
      description = "figaro angelus";
      wantedBy = lib.optional (cfg.importFrom == null) "multi-user.target";
      after = [ "network-online.target" ] ++ sockets
        ++ lib.optional (hostCredentials != { }) "figaro-credentials.service";
      wants = [ "network-online.target" ];
      requires = sockets
        ++ lib.optional (hostCredentials != { }) "figaro-credentials.service";
      stopIfChanged = false;
      startLimitIntervalSec = lib.mkIf cfg.socketActivation 0;
      restartTriggers = map (s: config.systemd.units.${s}.unit) sockets;
      path = cfg.toolPackages;
      environment = {
        HOME = cfg.stateDir;
        FIGARO_STATE_DIR = cfg.stateDir;
        FIGARO_CACHE_DIR = "${cfg.stateDir}/cache";
        FIGARO_CONFIG_BASE = "${configDir}";
        FIGARO_RUNTIME_DIR = cfg.runtimeDir;
        XDG_RUNTIME_DIR = cfg.runtimeDir;
        FIGARO_NO_SELF_SPAWN = "1";
      };
      serviceConfig = {
        Type = "notify";
        ExecStartPre = lib.optional (cfg.importFrom != null) "+${lib.getExe importStore}";
        TimeoutStartSec = if cfg.importFrom != null then "1h" else "60s";
        WatchdogSec = "60s";
        WatchdogSignal = "SIGQUIT";
        User = cfg.user;
        Group = cfg.user;
        ExecStart = "${lib.getExe cfg.package} --angelus";
        Delegate = true;
        Restart = "on-failure";
        RestartSec = 5;
        RestartPreventExitStatus = "75 78";
        KillMode = "mixed";
        TimeoutStopSec = 80;
        RuntimeDirectory = lib.removePrefix "/run/" cfg.runtimeDir;
        RuntimeDirectoryMode = runtimeMode;
        RuntimeDirectoryPreserve = true;
        ReadWritePaths = [ cfg.stateDir ];
        ProtectSystem = "strict";
        ProtectHome = true;
        PrivateTmp = true;
        ProtectKernelTunables = true;
        ProtectKernelModules = true;
        ProtectControlGroups = false;
        RestrictSUIDSGID = true;
        UMask = "0077";
        LoadCredential = map (id: "${id}:${credentialRelay}/${id}") (lib.attrNames hostCredentials);
        ImportCredential = lib.attrNames (lib.filterAttrs (_: src: src == "") cfg.credentials);
      } // lib.optionalAttrs cfg.socketActivation {
        Sockets = lib.concatStringsSep " " sockets;
        RestartSteps = 6;
        RestartMaxDelaySec = "5min";
      }
        // lib.optionalAttrs (cfg.memoryMax != null) { MemoryMax = cfg.memoryMax; };
    };

    environment.systemPackages = [ cfg.package ];
    environment.variables = {
      FIGARO_RUNTIME_DIR = cfg.runtimeDir;
      FIGARO_NO_SELF_SPAWN = "1";
      FIGARO_CONFIG_BASE = "${configDir}";
    };
  };
}
