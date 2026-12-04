# Third-party code and notices

Josjis is licensed under the [AGPL-3.0](../LICENSE). Its dependencies are listed in `go.mod`; each keeps its own licence.

## QR codes

`internal/qr` draws QR codes in the terminal: the two-factor key at `josjis init-admin`, and (later) the WireGuard device config. It is **original code**, written from ISO/IEC 18004, and uses no third-party library and no third-party source. It is not a copy of anyone's encoder.

It was considered to vendor Project Nayuki's "QR Code generator" (MIT licence, <https://www.nayuki.io/page/qr-code-generator-library>), but its repository has no Go version (only C, C++, Java, Python, Rust and TypeScript), so nothing could be vendored verbatim. The encoder here follows the same published specification, which is why the two agree on the algorithm, but shares no code with it.

What it supports: byte mode, error correction level M, versions 1 to 10 (up to 213 bytes); longer input is refused. The tests check it against the specification's tables, a Reed-Solomon known answer, and, when the `qrencode` program is installed, module by module against `qrencode` (the mask is forced to the one `qrencode` chose, because two encoders may break a penalty tie differently; both choices are valid and scan).
