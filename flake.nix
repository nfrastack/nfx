{
  description = "nfx - nfrastack container toolkit";

  inputs = { nixpkgs.url = "nixpkgs/nixos-unstable"; };
  outputs = { self, nixpkgs }:
    let
      version = "0.1.0";
      expectedGoVersion = "1.27";
      supportedSystems = [
        "x86_64-linux"
        "aarch64-linux"
      ];

      forAllSystems = nixpkgs.lib.genAttrs supportedSystems;
      nixpkgsFor = forAllSystems (system: import nixpkgs {
        inherit system;
        overlays = [
          (final: prev: {
            go = final.go_1_27;
          })
        ];
      });
    in {
      packages = forAllSystems (system:
        let
          pkgs = nixpkgsFor.${system};
          buildDate = pkgs.runCommand "build-date" {} ''
            date -u +%Y-%m-%dT%H:%M:%SZ > $out
          '';
          buildDateStr = builtins.readFile buildDate;
          buildCommit =
            if self ? dirtyShortRev && self.dirtyShortRev != null then self.dirtyShortRev
            else if self ? shortRev && self.shortRev != null then self.shortRev
            else "unknown";
        in assert nixpkgs.lib.assertMsg
          (nixpkgs.lib.versions.majorMinor pkgs.go.version == expectedGoVersion)
          "Go toolchain mismatch: nixpkgs provides ${pkgs.go.version}, expected ${expectedGoVersion}.x";
        {
          nfx = pkgs.buildGo127Module {
            pname = "nfx";
            version = "${version}";
            src = self;
            modRoot = "src";

            env = { CGO_ENABLED = "0"; };

            outputs = [ "out" ];

            meta = {
              description = "Nfrastack container utilities";
              homepage = "https://github.com/nfrastack/nfx";
              maintainer = [ "nfrastck" "tiredofit" ];
              license = pkgs.lib.licenses.agpl3Only;
              mainProgram = "nfx";
              outputsToInstall = [ "out" ];
            };

            ldflags = [
              "-s"
              "-w"
              "-X main.Version=${version}"
              "-X main.buildCommit=${buildCommit}"
              "-X main.BuildTime=${buildDateStr}"
            ];

            vendorHash = "sha256-B++vwR6KkUyhCMnAtGQgA/eug/BwuRTisGPHGqsLoZI=";

          };
          default = self.packages.${system}.nfx;
        });

      devShells = forAllSystems (system:
        let pkgs = nixpkgsFor.${system};
        in {
          default = pkgs.mkShell {
            buildInputs = with pkgs; [
              gnumake
              gnused
              go
            ];
          };
        });

      devShell = forAllSystems (system: self.devShells.${system}.default);
    };
}
