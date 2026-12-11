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

# Runs garm-reconcile against GARM on the machine of test-machine.nix.
#
# Each scenario is a desired state in `states`, which the test applies by
# calling garm-reconcile.

{
  lib,
  pkgs,
  garm-reconcile,
  garm,
  ...
}:

let
  machine = import ./test-machine.nix {
    inherit
      lib
      pkgs
      garm-reconcile
      garm
      ;
  };
  inherit (machine)
    hostIP
    garmURL
    pool
    template
    repository
    ;

  # Only GARM v0.2.2 has the agent settings of the controller, proxies and
  # forge instances.
  isV022 = lib.versionAtLeast garm.version "0.2.2";

  agentSettings = lib.optionalAttrs isV022 {
    allow_insecure_garm_agent = true;
    garm_agent_version = "v0.1.1";
  };

  # What the first apply changes of the controller.
  controllerFields = lib.sort lib.lessThan (
    [
      "agent_url"
      "callback_url"
      "enable_agent_tools_sync"
      "metadata_url"
      "webhook_url"
    ]
    ++ lib.attrNames agentSettings
  );

  # Nothing listens where the proxy points to: the runners reach everything
  # they need without it, which is the host.
  proxy = {
    http_proxy = "http://${hostIP}:3128";
    https_proxy = "http://${hostIP}:3128";
    no_proxy = hostIP;
  };

  base = machine.state // {
    controller = machine.state.controller // agentSettings;
  };

  # The base state with some sections of gitea replaced.
  withGitea = sections: base // { gitea = base.gitea // sections; };
  withPools =
    pools:
    withGitea {
      repositories."test/test" = repository // {
        inherit pools;
      };
    };

  movedPool = pool // {
    provider_name = "incus-other";
  };

  # The sections of gitea after its credentials got another name.
  renamed = {
    credentials.renamed = base.gitea.credentials.test;
    repositories."test/test" = repository // {
      credentials_name = "renamed";
      pools.second = movedPool;
    };
  };

  adopted =
    withGitea (
      renamed
      // {
        repositories."test/test" = renamed.repositories."test/test" // {
          pools = {
            second = movedPool;
            adopted = pool // lib.optionalAttrs isV022 { proxy = "egress"; };
          };
        };
      }
    )
    // lib.optionalAttrs isV022 { proxies.egress = proxy; };

  states = lib.mapAttrs (name: pkgs.writers.writeJSON "${name}.json") {
    initial = base;
    # Settings that garm applies to a pool in place.
    updated = withPools {
      first = pool // {
        tags = [
          "nixos-test"
          "updated"
        ];
        priority = 5;
        runner_bootstrap_timeout = 30;
      };
    };
    retemplated = withGitea {
      templates.other = template;
      repositories."test/test" = repository // {
        pools.first = pool // {
          template = "other";
        };
      };
    };
    replaced = withPools { second = pool; };
    # Two runners, of which the test keeps one busy.
    widened = withPools {
      second = pool // {
        min_idle_runners = 2;
        max_runners = 2;
      };
    };
    moved = withPools { second = movedPool; };
    renamed = withGitea renamed;
    relocated = withGitea (
      renamed
      // {
        endpoints.local = base.gitea.endpoints.local // {
          base_url = "http://${hostIP}:3001";
        };
      }
    );
    inherit adopted;
    # A pool for all repositories of Gitea, whose jobs ask for it by its
    # own label. Only applied where GARM has forge instances.
    instance = adopted // {
      gitea = adopted.gitea // {
        forge_instances.local = {
          credentials_name = "renamed";
          install_webhook = true;
          pools.instance = pool // {
            tags = [ "nixos-instance" ];
          };
        };
      };
    };
    # Nothing but the controller itself.
    empty = removeAttrs base [ "gitea" ];
  };
in

{
  name = "garm-reconcile";

  nodes.machine = {
    imports = [
      machine.node
      ./garm-module-next.nix
    ];
  };

  testScript = machine.testScript states + ''
    import re

    is_v022 = json.loads('${builtins.toJSON isV022}')

    with subtest("a new controller is set up as declared"):
        expect("plan", reconcile("plan", "initial"), [
            "create admin user admin",
            "garm is not initialized, apply creates everything that is declared",
        ])
        expect("apply", reconcile("apply", "initial"), [
            "create admin user admin",
            "update controller (garm_agent_releases_url)",
            "update controller (${lib.concatStringsSep ", " controllerFields})",
            "create gitea endpoint local",
            "create gitea credentials test",
            "create gitea template nixos",
            "create gitea repository test/test",
            "create gitea webhook test/test",
            "create gitea pool test/test/first",
        ])
        # The URL of the webhook ends in the ID of the controller.
        hooks = [h["config"]["url"] for h in gitea_api("GET", "repos/test/test/hooks")]
        assert len(hooks) == 1 and hooks[0].startswith("${garmURL}/webhooks/"), f"unexpected webhooks: {hooks}"
        add_profile()
        info = garm("controller show")
        agent_settings = json.loads('${
          builtins.toJSON (
            agentSettings
            // {
              inherit (base.controller) garm_agent_releases_url enable_agent_tools_sync;
            }
          )
        }')
        expect("agent settings", {k: info[k] for k in agent_settings}, agent_settings)
        expect("pools", list(pools()), ["first"])
        expect("template of the pool", pool("first")["template_name"], "nixos")

    with subtest("reconciling again changes nothing"):
        expect("plan", reconcile("plan", "initial", "-prune"), ["garm matches the desired state"])
        expect("apply", reconcile("apply", "initial", "-prune"), [])

    with subtest("the pool runs a job"):
        run_job("first-job", "first")

    with subtest("a pool is updated in place"):
        before = pools()["first"]
        change = "update gitea pool test/test/first (priority, runner_bootstrap_timeout, tags)"
        expect("plan", reconcile("plan", "updated"), [change])
        expect("pool after plan", pools()["first"], before)
        expect("apply", reconcile("apply", "updated"), [change])
        expect("plan after apply", reconcile("plan", "updated", "-prune"), ["garm matches the desired state"])
        after = pool("first")
        expect("ID of the pool", after["id"], before["id"])
        expect("tags", sorted(t["name"] for t in after["tags"]), ["nixos-test", "updated"])
        expect("priority", after["priority"], 5)
        expect("bootstrap timeout", after["runner_bootstrap_timeout"], 30)

        # What is no longer declared goes back to garm's default.
        expect("apply of the initial state", reconcile("apply", "initial"), [
            "update gitea pool test/test/first (priority, runner_bootstrap_timeout, tags)",
        ])
        expect("bootstrap timeout", pool("first")["runner_bootstrap_timeout"], 20)

    with subtest("a template is replaced"):
        expect("apply without prune", reconcile("apply", "retemplated"), [
            "create gitea template other",
            "update gitea pool test/test/first (template_id)",
        ])
        expect("template of the pool", pool("first")["template_name"], "other")
        expect("templates", sorted(t["name"] for t in garm("template list") if t["owner_id"] != "system"), ["nixos", "other"])
        expect("apply with prune", reconcile("apply", "retemplated", "-prune"), ["delete gitea template nixos"])
        expect("apply of the initial state", reconcile("apply", "initial", "-prune"), [
            "create gitea template nixos",
            "update gitea pool test/test/first (template_id)",
            "delete gitea template other",
        ])

    with subtest("without prune, nothing is deleted"):
        expect("plan", reconcile("plan", "empty"), ["garm matches the desired state"])
        expect("apply", reconcile("apply", "empty"), [])
        expect("pools", list(pools()), ["first"])
        expect("pool enabled", pools()["first"]["enabled"], True)

    with subtest("a rotated token is used"):
        gitea_api("DELETE", "users/test/tokens/first")
        new_token("second")
        # GARM keeps secrets to itself, so there is no change to report.
        expect("apply", reconcile("apply", "initial"), [])
        # Replacing a runner takes a token that works, to remove the old
        # one from Gitea and to register the new one.
        wait_until("waiting for an idle runner", lambda: unused_runner("first"))
        old = unused_runner("first")
        for name in old:
            # GARM refuses while the instance is not reported as running.
            wait_until(f"deleting {name}", lambda: machine.execute(f"garm-cli runner delete {name}")[0] == 0)
        wait_until("waiting for a new runner", lambda: set(unused_runner("first")) - set(old))

    with subtest("a replaced pool finishes its job before it is deleted"):
        # The job runs until the test releases it.
        start_job("slow", "first", "until [ -e /run/release ]; do sleep 1; done")
        wait_until("waiting for the job to start", lambda: job_status("slow") == ["running"])
        wait_until("waiting for garm to see the job", lambda: [r["runner_status"] for r in runners("first")] == ["active"])
        busy = [r["name"] for r in runners("first")]

        expect("plan", reconcile("plan", "replaced", "-prune"), [
            "create gitea pool test/test/second",
            "delete gitea pool test/test/first",
        ])
        expect("pools after plan", list(pools()), ["first"])
        expect("pool enabled after plan", pools()["first"]["enabled"], True)

        # The job outlasts the time garm-reconcile may wait for it. The
        # pool stays disabled, for another run to delete it.
        output = machine.fail(f"garm-reconcile apply -prune -drain-timeout 5s {states['replaced']} 2>&1")
        assert "waiting for the runners of gitea pool test/test/first: context deadline exceeded" in output, output
        expect("pools", sorted(pools()), ["first", "second"])
        expect("old pool enabled", pools()["first"].get("enabled", False), False)
        expect("runners of the old pool", [r["name"] for r in runners("first")], busy)
        expect("job", job_status("slow"), ["running"])

        # As a service that notifies systemd, garm-reconcile counts as
        # started once everything declared exists. It keeps running until
        # the old pool finished its job and is deleted.
        machine.succeed(
            "systemd-run --unit reconcile --property Type=notify --property RemainAfterExit=yes"
            f" garm-reconcile apply -prune {states['replaced']}"
        )
        wait_until(
            "waiting for the status of the service",
            lambda: machine.succeed("systemctl show -p StatusText --value reconcile").strip()
            == "waiting for the runners of gitea pool test/test/first",
        )
        expect("state of the service", machine.succeed("systemctl show -p SubState --value reconcile").strip(), "running")
        expect("job", job_status("slow"), ["running"])
        expect("runners of the old pool", [r["name"] for r in runners("first")], busy)

        machine.succeed(f"incus exec {busy[0]} -- touch /run/release")
        wait_until("waiting for the job", lambda: job_status("slow") == ["success"])
        wait_until("waiting for the old pool to be deleted", lambda: list(pools()) == ["second"])
        wait_until(
            "waiting for garm-reconcile to exit",
            lambda: machine.succeed("systemctl show -p SubState --value reconcile").strip() == "exited",
        )
        expect("result of the service", machine.succeed("systemctl show -p Result --value reconcile").strip(), "success")
        journal = machine.succeed("journalctl --no-pager -o cat -u reconcile").splitlines()
        assert "delete gitea pool test/test/first" in journal, f"unexpected journal: {journal}"
        run_job("on-second-pool", "second")
        assert all(i.startswith("second-") for i in instances()), f"unexpected instances: {instances()}"

    with subtest("a pool moves to another provider, its idle runner goes first"):
        expect("apply", reconcile("apply", "widened"), [
            "update gitea pool test/test/second (max_runners, min_idle_runners)",
        ])
        wait_until("waiting for two runners", lambda: len(unused_runner("second")) == 2)
        start_job("held", "second", "until [ -e /run/release ]; do sleep 1; done")
        wait_until(
            "waiting for garm to see the job",
            lambda: sorted(r["runner_status"] for r in runners("second")) == ["active", "idle"],
        )
        busy = [r["name"] for r in runners("second") if r["runner_status"] == "active"]
        old_pool = pools()["second"]["id"]

        # The provider is part of what identifies a pool.
        expect("plan", reconcile("plan", "moved", "-prune"), [
            "create gitea pool test/test/second",
            "delete gitea pool test/test/second",
        ])
        output = machine.fail(f"garm-reconcile apply -prune -drain-timeout 5s {states['moved']} 2>&1")
        assert "waiting for the runners of gitea pool test/test/second: context deadline exceeded" in output, output
        wait_until("waiting for the idle runner to be removed", lambda: pool_runners(old_pool) == busy)
        expect("job", job_status("held"), ["running"])

        machine.succeed(f"incus exec {busy[0]} -- touch /run/release")
        wait_until("waiting for the job", lambda: job_status("held") == ["success"])
        expect("apply", reconcile("apply", "moved", "-prune"), ["delete gitea pool test/test/second"])
        expect("providers", [p["provider_name"] for p in garm("pool list")], ["incus-other"])
        run_job("on-other-provider", "second")

    with subtest("credentials are renamed"):
        changes = [
            "create gitea credentials renamed",
            "update gitea repository test/test (credentials_name)",
            "delete gitea credentials test",
        ]
        expect("plan", reconcile("plan", "renamed", "-prune"), changes)
        expect("apply", reconcile("apply", "renamed", "-prune"), changes)
        expect("credentials", [c["name"] for c in garm("gitea credentials list")], ["renamed"])
        expect("plan after apply", reconcile("plan", "renamed", "-prune"), ["garm matches the desired state"])
        run_job("with-renamed-credentials", "second")

    with subtest("an endpoint in use keeps its URLs"):
        output = machine.fail(f"garm-reconcile apply {states['relocated']} 2>&1")
        assert "cannot be changed while credentials use the endpoint" in output, output

    with subtest("a pool created by hand is adopted"):
        machine.succeed(
            "garm-cli pool add --repo test/test --provider-name incus --image nixos --flavor default"
            " --tags nixos-test --runner-prefix adopted --max-runners 1 --min-idle-runners 0"
        )
        before = pools()["adopted"]["id"]
        plan = reconcile("plan", "adopted", "-prune")
        expect("proxies in the plan", plan[:-1], ["create proxy egress"] if is_v022 else [])
        assert plan[-1].startswith("update gitea pool test/test/adopted ("), f"unexpected plan: {plan}"
        expect("apply", reconcile("apply", "adopted", "-prune"), plan)
        expect("ID of the pool", pools()["adopted"]["id"], before)
        expect("template of the pool", pool("adopted")["template_name"], "nixos")
        expect("plan after apply", reconcile("plan", "adopted", "-prune"), ["garm matches the desired state"])

    if is_v022:
        with subtest("a pool gets its runners a proxy"):
            proxy = json.loads('${builtins.toJSON proxy}')
            expect("proxies", [{k: p.get(k) for k in ["name", *proxy]} for p in garm("proxy list")], [{"name": "egress", **proxy}])
            expect("proxy of the pool", pool("adopted")["proxy_name"], "egress")
            expect("proxy of the other pool", pool("second").get("proxy_name"), None)
            # GARM renders the proxy into the unit of the runner, which
            # the install script fetches.
            wait_until("waiting for a runner of adopted", lambda: unused_runner("adopted"))
            unit = machine.succeed(f"incus exec {unused_runner('adopted')[0]} -- sh -c 'cat /run/systemd/system/actions.runner.*.service'")
            for variable, setting in [("HTTP_PROXY", "http_proxy"), ("HTTPS_PROXY", "https_proxy"), ("NO_PROXY", "no_proxy")]:
                assert f'Environment="{variable}={proxy[setting]}"' in unit, f"unit of the runner lacks {variable}: {unit}"

    if is_v022:
        with subtest("a forge instance runs the jobs of all repositories"):
            expect("apply", reconcile("apply", "instance", "-prune"), [
                "create gitea forge instance local",
                "create gitea system webhook local",
                "create gitea forge instance pool local/instance",
            ])
            expect("plan after apply", reconcile("plan", "instance", "-prune"), ["garm matches the desired state"])
            # GARM installs a system webhook, which reaches it with the
            # jobs of every repository.
            hooks = [h["config"]["url"] for h in gitea_api("GET", "admin/hooks")]
            assert len(hooks) == 1 and hooks[0].startswith("${garmURL}/webhooks/"), f"unexpected system webhooks: {hooks}"
            # Only the runner of the forge instance has the label.
            run_job("on-instance", "instance", "nixos-instance")

    with subtest("the exported state matches the controller"):
        exported = machine.succeed(
            "garm-reconcile export -username admin"
            " -password-file /etc/garm-admin-password"
        )
        placeholder = "<fill in: the email of the admin user>"
        assert placeholder in exported, f"unexpected export: {exported}"
        machine.succeed(f"cat > /run/exported.yaml <<'EOF'\n{exported}\nEOF")
        output = machine.fail("garm-reconcile validate /run/exported.yaml 2>&1")
        assert "admin.email: the placeholder" in output, output
        with_profile = machine.succeed("garm-reconcile export 2>/dev/null")
        expect(
            "export with the profile of garm-cli",
            with_profile.replace("'<fill in: the name of the admin user>'", "admin"),
            exported,
        )
        exported = exported.replace(placeholder, "admin@example.com")
        secrets = re.findall(r"_secret: (\S+)", exported)
        expect("secrets", sorted(secrets), ["garm-admin-password", "gitea-renamed-token"])
        machine.succeed(
            "mkdir /run/exported",
            "cp /etc/garm-admin-password /run/exported/garm-admin-password",
            "cp /run/gitea-token /run/exported/gitea-renamed-token",
        )
        machine.succeed(f"cat > /run/exported/state.yaml <<'EOF'\n{exported}\nEOF")
        expect(
            "plan",
            machine.succeed(
                "CREDENTIALS_DIRECTORY=/run/exported garm-reconcile plan -prune /run/exported/state.yaml"
            ).splitlines(),
            ["garm matches the desired state"],
        )

    with subtest("everything is removed"):
        changes = reconcile("apply", "empty", "-prune")
        deleted = 3 if is_v022 else 2
        expect("deleted pools", sorted(changes[:deleted]), [
            *(["delete gitea forge instance pool local/instance"] if is_v022 else []),
            "delete gitea pool test/test/adopted",
            "delete gitea pool test/test/second",
        ])
        expect("apply", changes[deleted:], [
            "delete gitea repository test/test",
            *(["delete gitea forge instance local"] if is_v022 else []),
            "delete gitea template nixos",
            "delete gitea credentials renamed",
            "delete gitea endpoint local",
            *(["delete proxy egress"] if is_v022 else []),
        ])
        expect("plan", reconcile("plan", "empty", "-prune"), ["garm matches the desired state"])
        expect("instances", instances(), [])
        expect("repositories", garm("repository list"), [])
        expect("credentials", garm("gitea credentials list"), [])
        expect("endpoints", garm("gitea endpoint list"), [])
        # GARM removes its system webhook along with the forge instance.
        expect("system webhooks", gitea_api("GET", "admin/hooks"), [])
  '';
}
