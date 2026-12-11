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

# Upgrades GARM on the machine of test-machine.nix from one release to
# another the way a NixOS user does: by switching to a system with the newer
# package. The NixOS module of garm-reconcile provisions GARM, and its service
# runs again after the switch.
#
# The system that is switched to also gets `upgradeModules`, which stand in
# for what changes in nixpkgs along with the package.

{
  lib,
  pkgs,
  garm-reconcile,
  module,
  oldGarm,
  newGarm,
  upgradeModules,
  ...
}:

let
  machine = import ./test-machine.nix {
    inherit lib pkgs garm-reconcile;
    garm = oldGarm;
  };

  # For each upgrade, a setting of the controller that only the newer release
  # has, which garm-reconcile refuses for the older one, or { } for none.
  newSettings = {
    "0.2.1 0.2.2" = {
      allow_insecure_garm_agent = true;
    };
  };
  upgrade = "${oldGarm.version} ${newGarm.version}";
  newSetting =
    newSettings.${upgrade}
      or (throw "upgrade-test.nix: newSettings has no entry for the upgrade from ${oldGarm.version} to ${newGarm.version}");
  newSettingName =
    assert lib.length (lib.attrNames newSetting) == 1;
    lib.head (lib.attrNames newSetting);

  states = {
    initial = machine.state;
    extended = machine.state // {
      controller = machine.state.controller // newSetting;
    };
  };

  # The built-in template of the pools of Gitea on Linux.
  builtinTemplate = garm: "${garm.src}/internal/templates/userdata/gitea_linux_userdata.tmpl";

  # The IDs of the migrations a release of GARM records in its database,
  # sorted. Releases before v0.2.2 have none.
  migrations =
    garm:
    pkgs.runCommand "garm-${garm.version}-migrations" { inherit (garm) src; } ''
      touch $out
      [ -d $src/database/sql/migrations ] || exit 0
      for f in $src/database/sql/migrations/*.go; do
        case $f in *_test.go) continue ;; esac
        registered=$(grep -c 'Register(&gormigrate' $f || true)
        [ $registered = 0 ] && continue
        ids=$(sed -n 's/^[[:space:]]*ID:[[:space:]]*"\([^"]*\)".*/\1/p' $f)
        if [ $(echo "$ids" | grep -c .) != $registered ]; then
          echo "cannot tell the IDs of the migrations in $f" >&2
          exit 1
        fi
        echo "$ids" >> $out
      done
      LC_ALL=C sort -o $out $out
      [ -s $out ]
    '';
in

{
  name = "garm-reconcile-upgrade";

  _module.args.upgradeModules = lib.mkDefault [ ./garm-module-next.nix ];

  nodes.machine =
    { lib, pkgs, ... }:
    {
      imports = [
        machine.node
        module
      ];

      services.garm.provision = {
        enable = true;
        prune = true;
        settings = machine.state;
      };
      # The test creates the token of Gitea once the machine is up, so the
      # first run waits for the test to start it. Otherwise the service is
      # the one of the module.
      systemd.services.garm-provision.unitConfig.ConditionPathExists = "/run/gitea-token";

      environment.systemPackages = [ pkgs.sqlite ];

      specialisation.upgraded.configuration = {
        imports = upgradeModules;
        services.garm.package = lib.mkForce (machine.patch newGarm);
      };
    };

  testScript =
    { nodes, ... }:
    machine.testScript (lib.mapAttrs (name: pkgs.writers.writeJSON "${name}.json") states)
    + ''
      import re

      def provisioned(command, *flags):
          # The state and the secrets the service of the module applies.
          return machine.succeed(
              "systemd-run --wait --pipe --quiet ${
                lib.concatMapStringsSep " " (
                  c: "-p LoadCredential=${c}"
                ) nodes.machine.systemd.services.garm-provision.serviceConfig.LoadCredential
              }"
              f" garm-reconcile {command} {' '.join(flags)} ${nodes.machine.services.garm.provision.stateFile}"
          ).splitlines()

      def unit(name, *properties):
          show = machine.succeed(f"systemctl show -p {','.join(properties)} {name}")
          return dict(line.split("=", 1) for line in show.splitlines())

      def journal(invocation):
          machine.succeed("journalctl --sync")
          return machine.succeed(f"journalctl --no-pager -o cat _SYSTEMD_INVOCATION_ID={invocation}").splitlines()

      # The run of the service of the module and what it printed. The
      # service counts as started before it deletes what is not declared.
      def provisioning():
          wait_until(
              "waiting for the provisioning to finish",
              lambda: unit("garm-provision", "SubState")["SubState"] not in ["start", "running"],
          )
          status = unit("garm-provision", "InvocationID", "ActiveState", "SubState", "Result", "NRestarts")
          invocation = status.pop("InvocationID")
          expect("provisioning", status, {"ActiveState": "active", "SubState": "exited", "Result": "success", "NRestarts": "0"})
          return invocation, journal(invocation)

      # What garm logs at WARN or ERROR in this setup, by message.
      expected_logs = {
          # garm-reconcile asks for the controller info without a token
          # until garm answers.
          "failed to get auth token",
      }

      def unexpected_logs(invocation):
          unexpected = []
          for line in journal(invocation):
              if not re.search(r"\blevel=(WARN|ERROR)\b", line):
                  continue
              msg = re.search(r'\bmsg=(?:"([^"]*)"|(\S+))', line)
              if "migrat" in line or not msg or (msg[1] or msg[2]) not in expected_logs:
                  unexpected.append(line)
          return unexpected

      # The newer garm keeps running from the switch on, without logging
      # anything unexpected.
      def check_garm(invocation):
          status = unit("garm", "InvocationID", "ActiveState", "NRestarts")
          # NRestarts counts the restarts since the switch started garm.
          expect("garm", status, {"InvocationID": invocation, "ActiveState": "active", "NRestarts": "0"})
          expect("unexpected logs of garm", unexpected_logs(invocation), [])

      def template(name):
          return base64.b64decode(garm(f"template show {name}")["data"]).decode()

      def recorded_migrations():
          db = "/var/lib/garm/garm.db"
          if machine.succeed(f"sqlite3 {db} \"select count(*) from sqlite_master where name = 'migrations'\"").strip() == "0":
              return []
          return sorted(machine.succeed(f"sqlite3 {db} 'select id from migrations'").split())

      # What garm reports of the controller, without what it updates by itself.
      def stable_controller_info():
          return {k: v for k, v in garm("controller show").items() if not k.startswith("cached_")}

      def runner_names():
          return [r["name"] for r in runners("first")]

      builtin_before = open("${builtinTemplate oldGarm}").read()
      builtin_after = open("${builtinTemplate newGarm}").read()

      with subtest("the module provisions garm v${oldGarm.version}"):
          machine.succeed("systemctl start garm-provision")
          invocation, output = provisioning()
          # The output of the run is found, which the run after the switch
          # relies on.
          for change in ["create admin user admin", "create gitea pool test/test/first"]:
              assert change in output, f"{change} missing in {output}"
          add_profile()
          expect("version", garm("controller show")["version"], "v${oldGarm.version}")
          expect("plan", provisioned("plan", "-prune"), ["garm matches the desired state"])
          expect("migrations", recorded_migrations(), open("${migrations oldGarm}").read().split())
          expect("built-in template", template("gitea_linux"), builtin_before)
          run_job("before-upgrade", "first")
          # The runner of the job is replaced by one that survives the
          # upgrade. The switch must not interrupt the creation of its
          # instance or the deletion of the old one.
          wait_until(
              "waiting for the runner to be replaced",
              lambda: runner_names() == unused_runner("first") != [] and instances() == runner_names(),
          )

      ${lib.optionalString (newSetting != { }) ''
        with subtest("${newSettingName} is refused by garm v${oldGarm.version}"):
            before = stable_controller_info()
            status, out = machine.execute(f"garm-reconcile apply {states['extended']} 2>&1")
            expect("exit status", status, 3)
            assert "controller.${newSettingName} requires garm" in out, out
            expect("controller", stable_controller_info(), before)
            expect("plan", provisioned("plan", "-prune"), ["garm matches the desired state"])
      ''}
      info = stable_controller_info()
      pool_id = pools()["first"]["id"]
      runner = runner_names()
      declared = template("nixos")

      with subtest("the switch to v${newGarm.version} provisions garm again"):
          machine.succeed("${nodes.machine.system.build.toplevel}/specialisation/upgraded/bin/switch-to-configuration test")
          again, output = provisioning()
          assert again != invocation, "the provisioning did not run again"
          # The state was in place, so there is nothing to change.
          expect("output of the provisioning", output, [])
          garm_invocation = unit("garm", "InvocationID")["InvocationID"]
          check_garm(garm_invocation)

      with subtest("garm migrated its database and kept what it had"):
          expect("version", garm("controller show")["version"], "v${newGarm.version}")
          expect("migrations", recorded_migrations(), open("${migrations newGarm}").read().split())
          expect("controller ID", stable_controller_info()["controller_id"], info["controller_id"])
          expect("ID of the pool", pools()["first"]["id"], pool_id)
          expect("runners", runner_names(), runner)
          expect("runner", unused_runner("first"), runner)
          expect("instances", instances(), runner)
          expect("plan", provisioned("plan", "-prune"), ["garm matches the desired state"])

      with subtest("the runner from before the upgrade runs a job"):
          # The profile of garm-cli is from before the upgrade as well.
          expect("runners", runner_names(), runner)
          taken = set(used)
          run_job("after-upgrade", "first")
          expect("runner of the job", used - taken, set(runner))

      with subtest("the built-in templates are only replaced on request"):
          expect("built-in template", template("gitea_linux"), builtin_before)
          expect("declared template", template("nixos"), declared)
          if builtin_before == builtin_after:
              machine.log("both releases ship the same built-in template, there is nothing to restore")
          else:
              machine.succeed("garm-cli template restore")
              expect("built-in template", template("gitea_linux"), builtin_after)
              expect("declared template", template("nixos"), declared)
              expect("plan", provisioned("plan", "-prune"), ["garm matches the desired state"])

      ${lib.optionalString (newSetting != { }) ''
        with subtest("${newSettingName} applies to garm v${newGarm.version}"):
            expect("apply", reconcile("apply", "extended"), ["update controller (${newSettingName})"])
            expect("setting", garm("controller show")["${newSettingName}"], json.loads('${
              builtins.toJSON newSetting.${newSettingName}
            }'))
            expect("plan", reconcile("plan", "extended", "-prune"), ["garm matches the desired state"])
      ''}
      with subtest("garm ran without restarts or unexpected logs"):
          check_garm(garm_invocation)
    '';
}
