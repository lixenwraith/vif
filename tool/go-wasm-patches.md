# Applying both compiler patches to stock Go from a clean slate

These instructions apply both Wasm patches to Go's source and build it:

- [go-findfunctab](go-findfunctab/README.md): PR for it submitted, earliest
  availability v1.29 if all goes smoothly.
- [go-wasmthreads](go-wasmthreads/README.md): issue over 8 years old, new activity
  on it, but unlikely it arrives before v1.30.

The patches need review and test on every Go minor and patch release.

```bash
# Adjust platform and target directory if needed
curl -fsSL https://go.dev/dl/go1.27.5.linux-amd64.tar.gz | tar -C /tmp -xz

# Go needs a separate bootstrapper to build itself; sudo installs the result
GOROOT_BOOTSTRAP=/tmp/go tool/go-wasmthreads/go1.27.5/build-go.sh /usr/local/go tool/go-findfunctab/wasm-findfunctab.patch

rm -rf /tmp/go    # then /usr/local/go/bin goes first on PATH
```
