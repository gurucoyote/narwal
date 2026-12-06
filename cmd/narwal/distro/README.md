# distro

The rootfs tar a release binary carries, built by

    scripts/make-narwal-distro.sh --embed

The tar is build output (3,7 MB), so it is not in git: a Windows build passes
`-tags narwal_distro` and must have the file here, every other build does not
need it and says so when a Windows user runs wsl-init without one.
