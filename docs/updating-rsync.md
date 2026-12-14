# Updating the rsync in the agent image

Kind: how-to (for the maintainer). The agent image holds a static `rsync` that moves a volume to
another node ([../SPEC.md](../SPEC.md) 6.9). [../THIRD_PARTY.md](../THIRD_PARTY.md) says what it is and
under which license. Its version and the checksum of its source are in
[../tools/build_rsync.py](../tools/build_rsync.py), and nowhere else. `govulncheck` does not see its
vulnerabilities: read the release notes and the security advisories of
https://github.com/RsyncProject/rsync when you make a release (the checks of
[security-policies.md](security-policies.md)).

## Steps

1. Download the tarball and its `.asc` from https://download.samba.org/pub/rsync/src/ and the same
   tarball from the GitHub release of `RsyncProject/rsync`; the two files must have the same SHA-256.
2. Check the signature: `gpg --verify rsync-X.Y.Z.tar.gz.asc rsync-X.Y.Z.tar.gz`. Write down the
   fingerprint of the key and check that the account that published the release on GitHub is the owner
   of that key.
3. Put the version and the SHA-256 into `VERSION` and `SHA256` of `tools/build_rsync.py`. If the build
   needs other libraries, change the `apk add` line of `Dockerfile.agent`.
4. `docker build -f Dockerfile.agent -t agent-test .`, then
   `docker run --rm --entrypoint /usr/bin/rsync agent-test --version` prints the new version.
5. Run `python3 tools/door_e2e.py` on a cluster (see [testing.md](testing.md)) and add the change to the
   changelog.

## What was run

**2026-12-14, rsync 3.5.2:** the tarball from samba.org and the one from the GitHub release have the
same SHA-256 (`a10d5918...f6c8`). `gpg --verify` of the `.asc`: a good signature of the key with the
fingerprint `C0E1 0545 0570 4F75 7D92 5AB2 6A64 E8AA 2EFB CF5D` (user ID "Zen Dodd"; subkey
`8EDF 88F4 731A 1E8B 45D6 7FBE 6909 546B 2C52 EC2D`), which gpg does not consider trusted. The GitHub
release of `RsyncProject/rsync` was published by the account `steadytao`, which is the owner of that
key as far as the commit authors show. **Not established:** an independent proof that this key is the
maintainer's (no web of trust, no statement in a second place was read).
