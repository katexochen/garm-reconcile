# Copyright 2026 Paul Meyer
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# The machine of the VM tests: GARM with a local Gitea as the forge and Incus
# as the provider, so that pools get real runners that execute real jobs. The
# setup follows the garm-incus test of nixpkgs: everything runs offline, with
# a stub in place of the release feed of the Gitea runner.
#
# `testScript` takes the desired states of a test by name, sets the machine
# up and defines the helpers of the test.

{
  lib,
  pkgs,
  garm-reconcile,
  garm,
}:

let
  releases = import "${pkgs.path}/nixos/release.nix" {
    configuration =
      { pkgs, ... }:
      {
        documentation.enable = lib.mkForce false;
        documentation.nixos.enable = lib.mkForce false;
        system.installer.channel.enable = lib.mkForce false;
        environment.etc."nix/registry.json".text = lib.mkForce "{}";

        # GARM passes the runner install script as cloud-init user data.
        services.cloud-init.enable = true;
        services.cloud-init.settings.datasource_list = [ "LXD" ];

        systemd.tmpfiles.rules = [
          "L /dev/lxd - - - - /dev/incus"
          "L+ /bin/bash - - - - ${lib.getExe pkgs.bash}"
        ];

        users.groups.runner = { };
        users.users.runner = {
          isNormalUser = true;
          group = "runner";
          extraGroups = [ "wheel" ];
          shell = pkgs.bash;
        };
        security.sudo.wheelNeedsPassword = false;

        systemd.settings.Manager.DefaultEnvironment = "PATH=/run/current-system/sw/bin";

        environment.systemPackages = [
          pkgs.gitea-actions-runner
          pkgs.curl
        ];
      };
  };
  system = pkgs.stdenv.hostPlatform.system;
  incusImageMeta =
    releases.incusContainerMeta.${system} + "/tarball/nixos-image-lxc-*-${system}.tar.xz";
  incusImageRoot = releases.incusContainerImage.${system} + "/nixos-lxc-image-${system}.squashfs";
in

rec {
  # The host as seen from the runner containers.
  hostIP = "10.0.10.1";
  garmURL = "http://${hostIP}:9997";

  # /etc/systemd/system is read-only on NixOS, so the runner unit goes to
  # /run and is started without being enabled.
  runnerInstallTemplate = pkgs.runCommand "gitea-runner-install-nixos.tmpl" { inherit (garm) src; } ''
    sed -e 's|/etc/systemd/system|/run/systemd/system|g' \
        -e 's|systemctl enable --now|systemctl start|g' \
        $src/internal/templates/userdata/gitea_linux_userdata.tmpl > $out
    grep -q /run/systemd/system $out
  '';

  # GARM replaces a runner that was deleted when it next checks on its
  # runners, which it only does every five minutes. GARM v0.2.2 replaces the
  # runner of a completed job right away, but not one that is deleted by hand.
  patch =
    garm:
    garm.overrideAttrs (old: {
      postPatch = old.postPatch or "" + ''
        substituteInPlace runner/common/pool.go \
          --replace-fail "PoolReapTimeoutInterval   = 5 * time.Minute" "PoolReapTimeoutInterval   = 10 * time.Second"
      '';
    });

  adminPassword = "CbIhvLQTXCCfVROvLcJ2B7A85BGWbasV";

  pool = {
    provider_name = "incus";
    image = "nixos";
    flavor = "default";
    os_type = "linux";
    os_arch = "amd64";
    tags = [ "nixos-test" ];
    template = "nixos";
    min_idle_runners = 1;
    max_runners = 1;
    enabled = true;
  };

  template = {
    os_type = "linux";
    data._secret = "${runnerInstallTemplate}";
  };

  repository = {
    credentials_name = "test";
    # GARM learns from the webhook which runner executes a job. Without
    # it, it takes a busy runner for idle and removes it on request, as
    # Gitea does not refuse to delete a runner that executes a job.
    install_webhook = true;
    pools.first = pool;
  };

  # What every supported release of GARM has.
  state = {
    admin = {
      username = "admin";
      email = "admin@example.com";
      password._secret = "/etc/garm-admin-password";
    };
    controller = {
      metadata_url = "${garmURL}/api/v1/metadata";
      callback_url = "${garmURL}/api/v1/callbacks";
      agent_url = "${garmURL}/agent";
      webhook_url = "${garmURL}/webhooks";
      # The stub is not of garm-agent, but lists releases, which is all
      # GARM v0.2.2 asks of a new URL.
      garm_agent_releases_url = "http://${hostIP}:8080/releases.json";
      enable_agent_tools_sync = true;
    };
    gitea = {
      endpoints.local = {
        api_base_url = "http://${hostIP}:3000";
        base_url = "http://${hostIP}:3000";
        tools_metadata_url = "http://${hostIP}:8080/releases.json";
      };
      # The token is created by the test.
      credentials.test = {
        endpoint = "local";
        pat.oauth2_token._secret = "/run/gitea-token";
      };
      templates.nixos = template;
      repositories."test/test" = repository;
    };
  };

  node =
    { pkgs, ... }:
    {
      virtualisation = {
        cores = 2;
        memorySize = 4096;
        diskSize = 8192;
        incus = {
          enable = true;
          preseed = {
            networks = [
              {
                name = "incusbr0";
                type = "bridge";
                config = {
                  "ipv4.address" = "${hostIP}/24";
                  "ipv4.nat" = "true";
                };
              }
            ];
            profiles = [
              {
                name = "default";
                devices = {
                  eth0 = {
                    name = "eth0";
                    network = "incusbr0";
                    type = "nic";
                  };
                  root = {
                    path = "/";
                    pool = "default";
                    type = "disk";
                  };
                };
              }
            ];
            storage_pools = [
              {
                name = "default";
                driver = "dir";
              }
            ];
          };
        };
      };
      networking.nftables.enable = true;
      networking.firewall.trustedInterfaces = [ "incusbr0" ];

      services.gitea = {
        enable = true;
        settings.server = {
          HTTP_ADDR = "0.0.0.0";
          ROOT_URL = "http://${hostIP}:3000/";
        };
        settings.service.DISABLE_REGISTRATION = true;
        settings.actions.ENABLED = true;
        # Gitea does not send webhooks to private addresses by default.
        settings.security.ALLOWED_HOST_LIST = hostIP;
      };

      # Stub for the release feed and download server of the Gitea runner.
      services.nginx = {
        enable = true;
        virtualHosts.tools = {
          listen = [
            {
              addr = "0.0.0.0";
              port = 8080;
            }
          ];
          root = pkgs.runCommand "garm-tools-stub" { } ''
            mkdir $out
            ln -s ${lib.getExe pkgs.gitea-actions-runner} $out/gitea-runner
            ln -s ${
              pkgs.writers.writeJSON "releases.json" [
                {
                  tag_name = "v${pkgs.gitea-actions-runner.version}";
                  name = "v${pkgs.gitea-actions-runner.version}";
                  assets = [
                    {
                      name = "gitea-runner-v${pkgs.gitea-actions-runner.version}-linux-amd64";
                      browser_download_url = "http://${hostIP}:8080/gitea-runner";
                    }
                  ];
                }
              ]
            } $out/releases.json
          '';
        };
      };

      services.garm = {
        enable = true;
        package = patch garm;
        settings = {
          default.enable_webhook_management = true;
          apiserver.bind = "0.0.0.0";
          jwt_auth.secret._secret = "/etc/garm-jwt-secret";
          database.passphrase._secret = "/etc/garm-db-passphrase";
          # Two names for the same provider, to move a pool between them.
          provider =
            map
              (name: {
                inherit name;
                description = "Incus external provider";
                provider_type = "external";
                external = {
                  provider_executable = lib.getExe pkgs.garm-provider-incus;
                  config_file = pkgs.writers.writeTOML "incus-provider.toml" {
                    unix_socket_path = "/var/lib/incus/unix.socket";
                    project_name = "default";
                    instance_type = "container";
                    include_default_profile = false;
                    image_remotes.images = {
                      addr = "https://127.0.0.1";
                      public = true;
                      protocol = "simplestreams";
                    };
                  };
                };
              })
              [
                "incus"
                "incus-other"
              ];
        };

      };
      systemd.services.garm.serviceConfig.SupplementaryGroups = [ "incus-admin" ];
      environment.etc."garm-jwt-secret".text = "uhAVE3d5hiA4f93yPJcVo5xRbvUSbvVUSLGC8tG8WTzxtqtS";
      environment.etc."garm-db-passphrase".text = "6ahIZPHobW5SvKR92a8nrahCLsZvWBnD";
      environment.etc."garm-admin-password".text = adminPassword;

      environment.systemPackages = [
        garm-reconcile
        pkgs.gitea
      ];
    };

  testScript = states: ''
    import base64
    import json
    from datetime import timedelta

    states = json.loads('${builtins.toJSON states}')

    # A workflow that runs once, when it is pushed.
    def workflow(name, command, label):
        return base64.b64encode(f"""
    on:
      push:
        paths: [.gitea/workflows/{name}.yaml]
    jobs:
      test:
        runs-on: {label}
        steps:
          - run: {command}
    """.encode()).decode()

    def gitea_api(method, path, body=None):
        data = f" -H 'Content-Type: application/json' -d '{json.dumps(body)}'" if body is not None else ""
        out = machine.succeed(
            f"curl --fail --silent --show-error -X {method} http://localhost:3000/api/v1/{path}"
            f" -u test:totallysafe{data}"
        )
        return json.loads(out) if out.strip() else None

    def new_token(name):
        token = gitea_api("POST", "users/test/tokens", {"name": name, "scopes": ["all"]})["sha1"]
        machine.succeed(f"install -m 0600 /dev/stdin /run/gitea-token <<< '{token}'")

    def reconcile(command, state, *flags):
        return machine.succeed(f"garm-reconcile {command} {' '.join(flags)} {states[state]}").splitlines()

    def add_profile():
        machine.succeed(
            "garm-cli profile add --name garm --url http://127.0.0.1:9997"
            " --username admin --password ${adminPassword}"
        )

    def expect(what, got, want):
        assert got == want, f"{what}: got {got}, want {want}"

    def garm(command):
        # An empty list is printed as null.
        return json.loads(machine.succeed(f"garm-cli {command} --format json")) or []

    def pools():
        return {p["runner_prefix"]: p for p in garm("pool list")}

    def pool(prefix):
        return garm(f"pool show {pools()[prefix]['id']}")

    def runners(prefix):
        return [r for r in garm("runner list") if r["name"].startswith(prefix + "-")]

    def pool_runners(pool_id):
        return [r["name"] for r in garm("runner list") if r.get("pool_id") == pool_id]

    def instances():
        return machine.succeed("incus list -c n --format csv").split()

    def push(name, command, label):
        gitea_api("POST", f"repos/test/test/contents/.gitea/workflows/{name}.yaml", {
            "content": workflow(name, command, label),
            "message": f"add {name}",
        })

    def job_status(name):
        tasks = gitea_api("GET", "repos/test/test/actions/tasks")["workflow_runs"]
        status = [t["status"] for t in tasks if t["workflow_id"] == f"{name}.yaml"]
        assert "failure" not in status, f"job {name} failed"
        return status

    def dump_diagnostics():
        machine.log(machine.execute("journalctl --no-pager -u garm -n 60")[1])
        machine.log(machine.execute("garm-cli runner list; garm-cli pool list; incus list")[1])
        machine.log(machine.execute("curl --silent -u test:totallysafe http://localhost:3000/api/v1/repos/test/test/actions/tasks")[1])

    def wait_until(description, condition):
        try:
            with machine.nested(description):
                retry(lambda _: condition(), timeout=timedelta(minutes=10))
        except Exception:
            dump_diagnostics()
            raise

    # Runners that took a job. Gitea does not tell which runner finished a
    # job, so garm reports them as idle until it next checks on its runners.
    used = set()

    # A runner reports itself idle before the provider finished creating its
    # instance, which garm only marks as running afterwards.
    def unused_runner(prefix):
        status = {r["name"]: r for r in runners(prefix) if r["name"] not in used}
        assert "failed" not in [r["runner_status"] for r in status.values()], f"a runner of {prefix} failed"
        return [name for name, r in status.items() if r["runner_status"] == "idle" and r["status"] == "running"]

    def start_job(name, prefix, command, label="nixos-test"):
        wait_until(f"waiting for a runner of {prefix}", lambda: unused_runner(prefix))
        used.update(unused_runner(prefix))
        push(name, command, label)

    def run_job(name, prefix, label="nixos-test"):
        start_job(name, prefix, "echo it works", label)
        wait_until(f"waiting for the job {name}", lambda: job_status(name) == ["success"])

    machine.wait_for_unit("incus-preseed.service")
    machine.succeed("incus image import ${incusImageMeta} ${incusImageRoot} --alias nixos")

    machine.wait_for_unit("gitea.service")
    machine.wait_for_open_port(3000)
    # Forge instances need the token of an administrator.
    machine.succeed(
        "su -l gitea -c 'GITEA_WORK_DIR=/var/lib/gitea gitea admin user create"
        " --admin --username test --password totallysafe --email test@localhost'"
    )
    new_token("first")
    gitea_api("POST", "user/repos", {"name": "test", "auto_init": True})
    machine.wait_for_unit("garm.service")
  '';
}
