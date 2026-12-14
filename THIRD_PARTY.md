# Third-party software in the images

## rsync (agent image only)

The agent image contains `/usr/bin/rsync`, the original **rsync** (https://rsync.samba.org/),
built static from the release tarball. It is used to move a volume to another node
(SPEC 6.9); the agent runs it with an argument list and no shell.

- Version: see `VERSION` in [tools/build_rsync.py](tools/build_rsync.py) (it is the one place).
- License: **GNU General Public License, version 3 or later**. The text is in the image at
  `/licenses/rsync-COPYING`. rsync is a separate program that the agent starts as a
  process; it is not linked into the agent, which keeps the license of this project (MIT).
- Source: the tarball named by `URL` in `tools/build_rsync.py`, with the sha256 in the same file.
  The exact build recipe (configure options, the Alpine base image by digest) is in
  `Dockerfile.agent` and `tools/build_rsync.py`. On request, and for three years after a
  release, the maintainer will also send the source of the rsync of that release.
- Not part of the image: the Go programs are built from this repository only.
