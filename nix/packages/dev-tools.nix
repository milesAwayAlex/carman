# What working on this repository needs besides a shell and git: the tools
# its checks and its deploy script call. The development shell has them, and
# as a package they can be put where there is no Nix to run a shell with,
# such as an agent's image.
{
  lib,
  stdenv,
  buildEnv,
  go,
  kubernetes-helm,
  gcc,
}:

buildEnv {
  name = "carman-dev-tools";
  paths = [
    go
    kubernetes-helm
  ]
  # A C compiler, for Go's race detector (go test -race needs cgo), which
  # scripts/test.sh runs where there is one. On Linux only: a Mac has its
  # own with the system's developer tools, which this one would shadow.
  # With a compiler on the path go builds with cgo unless told otherwise:
  # what is built for an image says CGO_ENABLED=0 itself.
  ++ lib.optional stdenv.isLinux gcc;
}
