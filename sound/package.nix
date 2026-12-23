# sxsw-sound, the SXSW tracker's sound analysis worker (C++23, Essentia + ONNX
# Runtime; docver sxsw-artist-insights changes/sound-analysis.md). callPackage style:
# essentia is the fleet's package (app_deploy pkgs/essentia/package.nix), e.g.
#
#   pkgs.callPackage ./sound/package.nix {
#     essentia = pkgs.callPackage <app_deploy>/pkgs/essentia/package.nix {};
#   }
#
# The models (CC BY-NC-ND) are not part of this package: the worker reads them from
# --models DIR or $SXSW_SOUND_MODELS. `doCheck` runs the unit tests; the parity test
# against the trial needs the trial's clips and is run by hand (README.md).
{ lib, stdenv, cmake, ninja, pkg-config, essentia, onnxruntime, curl, nlohmann_json }:
stdenv.mkDerivation {
  pname = "sxsw-sound";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ./.;
    fileset = lib.fileset.unions [ ./CMakeLists.txt ./src ./tests ];
  };

  nativeBuildInputs = [ cmake ninja pkg-config ];
  buildInputs = [ essentia onnxruntime curl nlohmann_json ];

  cmakeFlags = [
    (lib.cmakeFeature "ESSENTIA_REV" (builtins.substring 0 7 essentia.src.rev))
  ];

  doCheck = true;

  meta = {
    description = "Sound analysis worker for the SXSW tracker (Essentia + ONNX Runtime)";
    homepage = "https://github.com/bjerre-io/sxsw-mcp";
    license = lib.licenses.agpl3Plus; # links Essentia (AGPL-3.0-or-later)
    platforms = lib.platforms.linux; # memfd_create
    mainProgram = "sxsw-sound";
  };
}
