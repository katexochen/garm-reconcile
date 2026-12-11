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

# Stands in for the planned change to the garm module of nixpkgs, which starts
# GARM with --config instead of -config: v0.2.2 only takes the former, v0.2.1
# both. Goes away once the nixpkgs of the flake has that change.

{ config, lib, ... }:

{
  systemd.services.garm.serviceConfig.ExecStart =
    lib.mkForce "${lib.getExe config.services.garm.package} --config %t/garm/config.toml";
}
