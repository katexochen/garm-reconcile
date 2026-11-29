# The releases of GARM that garm-reconcile supports, by version.
{ lib, garm }:

assert garm.version == "0.2.1";

{
  "0.2.1" = garm;

  "0.2.2" = garm.overrideAttrs (
    finalAttrs: prevAttrs: {
      version = "0.2.2";
      src = prevAttrs.src.override {
        hash = "sha256-vkYwkrOTcaUSqyjzKtTaTGAqKRuiud4ddDiAmewd3UU=";
      };
      passthru = prevAttrs.passthru // {
        webapp = prevAttrs.passthru.webapp.overrideAttrs (prevWebapp: {
          npmDeps = prevWebapp.npmDeps.overrideAttrs {
            outputHash = "sha256-6gB1pPiwv6X/95OxKUbQcfvsC6tqBYKSwXYHvnrL+bo=";
          };
        });
      };
    }
  );
}
