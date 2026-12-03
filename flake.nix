{
  description = "dux-lyrics - LRCLIB-compatible lyrics API on dux-go";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "x86_64-darwin"
        "aarch64-darwin"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});

      mkDuxLyrics =
        pkgs:
        pkgs.buildGoModule {
          pname = "dux-lyrics";
          version = "0-unstable-${self.shortRev or "dirty"}";
          src = self;
          # dependencies are vendored, so the build needs no module proxy and no hash
          vendorHash = null;
          subPackages = [ "." ];
          env.CGO_ENABLED = "0";
          ldflags = [
            "-s"
            "-w"
          ];
          meta = {
            description = "LRCLIB-compatible lyrics API backed by dux-go";
            homepage = "https://github.com/Keyruu/dux-lyrics";
            mainProgram = "dux-lyrics";
            platforms = pkgs.lib.platforms.unix;
          };
        };
    in
    {
      packages = forAllSystems (
        pkgs:
        let
          dux-lyrics = mkDuxLyrics pkgs;
        in
        {
          inherit dux-lyrics;
          default = dux-lyrics;

          docker = pkgs.dockerTools.buildLayeredImage {
            name = "dux-lyrics";
            tag = "local";
            contents = [
              dux-lyrics
              pkgs.dockerTools.caCertificates
            ];
            # the cache lives in a volume; make the mount point writable for the
            # unprivileged user before Docker seeds the volume from it
            extraCommands = ''
              mkdir -p data
              chmod 0777 data
            '';
            config = {
              Entrypoint = [ "/bin/dux-lyrics" ];
              User = "65534:65534"; # nobody; nothing needs root, 8787 is unprivileged
              # Configured by environment (a flag still wins): bridge users set
              # DUX_LYRICS_ADDR=0.0.0.0:8787 and publish the port on host loopback.
              # Loopback is the default because with host networking a container
              # binds the host's interfaces, not its own.
              Env = [
                "DUX_LYRICS_ADDR=127.0.0.1:8787"
                "DUX_LYRICS_CACHE_DIR=/data"
                "SSL_CERT_FILE=/etc/ssl/certs/ca-bundle.crt"
              ];
              ExposedPorts."8787/tcp" = { };
              Volumes."/data" = { };
              Labels = {
                "org.opencontainers.image.source" = "https://github.com/Keyruu/dux-lyrics";
                "org.opencontainers.image.revision" = self.rev or "dirty";
                "org.opencontainers.image.description" = "LRCLIB-compatible lyrics API backed by dux-go";
                "org.opencontainers.image.licenses" = "MIT";
              };
            };
          };
        }
      );

      checks = forAllSystems (pkgs: {
        # buildGoModule runs the package's own tests in its check phase
        default = self.packages.${pkgs.stdenv.hostPlatform.system}."dux-lyrics";
      });

      formatter = forAllSystems (pkgs: pkgs.nixfmt-rfc-style);

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gopls
            gotools
            nixfmt-rfc-style
          ];
          env.CGO_ENABLED = "0";
        };
      });
    };
}
