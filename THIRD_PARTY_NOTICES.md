<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Third-party notices

meshi is licensed under the Apache License 2.0 ([LICENSE](LICENSE)).
It contains the third-party material below, under its own licence. The
Go modules in `go.mod` and the npm packages in `ui/package.json` keep
their licences, which come with their sources; this file lists the
material that is copied into meshi's own tree or whose notice the
licence asks to be shown with the build. The packages and the archives of
a release have the licences of those modules and npm packages as well, in
the file `THIRD_PARTY_LICENSES`, which the build writes.

## SecLists

The list of common passwords that local users may not choose,
`internal/auth/local/password/blocklist.txt.gz`, is SecLists'
`Passwords/Common-Credentials/xato-net-10-million-passwords-100000.txt`
(SHA-256 of the text
`1472aafa2561df5e3293aee252aee3ca660c12b399a283cf808bb01b39be388b`),
unchanged and compressed with `gzip -9 -n`.
Source: <https://github.com/danielmiessler/SecLists>.

```text
MIT License

Copyright (c) 2018 Daniel Miessler

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## uqr

The UI draws the QR code of the TOTP set-up with the npm package `uqr`
(version 0.1.3, `ui/package.json`), which the build bundles into the
UI's files and so into the `meshi` binary.
Source: <https://github.com/unjs/uqr>.

```text
MIT License

Copyright (c) Project Nayuki
Copyright (c) 2023 Anthony Fu <https://github.com/antfu>

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## xterm.js

The UI draws [a terminal on a host](docs/ui.md#a-terminal-on-the-server) with
the npm packages `@xterm/xterm` (version 6.0.0) and `@xterm/addon-fit` (version
0.11.0, `ui/package.json`), which the build bundles into the UI's files and so
into the `meshi` binary. The first has parts of Visual Studio Code in it
(`src/vs`, "Copyright (c) Microsoft Corporation"), under the MIT licence too.
Source: <https://github.com/xtermjs/xterm.js>.

```text
MIT License

Copyright (c) 2019, The xterm.js authors (https://github.com/xtermjs/xterm.js)
Copyright (c) Microsoft Corporation
Copyright (c) 2017-2019, The xterm.js authors (https://github.com/xtermjs/xterm.js)
Copyright (c) 2014-2016, SourceLair Private Company (https://www.sourcelair.com)
Copyright (c) 2012-2013, Christopher Jeffrey (https://github.com/chjj/)

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in
all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
THE SOFTWARE.
```

## SQLite and its Go driver

The store in `internal/sqlstore` uses SQLite through the Go module
`modernc.org/sqlite` (v1.64.0), which is SQLite's C code translated to
Go, with `modernc.org/libc`, `modernc.org/mathutil` and
`modernc.org/memory`. The `meshi` binary contains them, and uses them
with `--database`.
Sources: <https://sqlite.org/>, <https://gitlab.com/cznic/sqlite>.

SQLite itself is in the public domain: "All of the code and
documentation in SQLite has been dedicated to the public domain by the
authors" (`LICENSE-SQLITE` in the module). The Go modules have the BSD
3-Clause licence; `modernc.org/libc` also holds code of Go, musl libc,
go-netdb and nixpkgs, under the BSD and MIT licences in its
`LICENSE-3RD-PARTY.md`, and `modernc.org/memory` code of Go and of
mmap-go, under the BSD 3-Clause licences in its `LICENSE-GO` and
`LICENSE-MMAP-GO`.

```text
Copyright (c) 2017 The Sqlite Authors. All rights reserved.
Copyright (c) 2017 The Libc Authors. All rights reserved.
Copyright (c) 2014 The mathutil Authors. All rights reserved.
Copyright (c) 2017 The Memory Authors. All rights reserved.
Copyright (c) 2009 The Go Authors. All rights reserved.
Copyright (c) 2011, Evan Shaw <edsrzf@gmail.com>. All rights reserved.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are met:

1. Redistributions of source code must retain the above copyright notice, this
list of conditions and the following disclaimer.

2. Redistributions in binary form must reproduce the above copyright notice,
this list of conditions and the following disclaimer in the documentation
and/or other materials provided with the distribution.

3. Neither the name of the copyright holder nor the names of its contributors
may be used to endorse or promote products derived from this software without
specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS "AS IS" AND
ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE IMPLIED
WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE
DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT HOLDER OR CONTRIBUTORS BE LIABLE
FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL
DAMAGES (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR
SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER
CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY,
OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

## The Go driver of PostgreSQL

The store in `internal/sqlstore` also has a side for PostgreSQL, which
nothing in `meshi` turns on yet. It uses the Go module
`github.com/jackc/pgx/v5` (v5.13.0), with `github.com/jackc/pgpassfile`,
`github.com/jackc/pgservicefile` and `github.com/jackc/puddle/v2`. The
`meshi` binary contains them. All four have the MIT licence.
Sources: <https://github.com/jackc>.

```text
Copyright (c) 2013-2021 Jack Christensen
Copyright (c) 2019 Jack Christensen
Copyright (c) 2020 Jack Christensen
Copyright (c) 2018 Jack Christensen

MIT License

Permission is hereby granted, free of charge, to any person obtaining
a copy of this software and associated documentation files (the
"Software"), to deal in the Software without restriction, including
without limitation the rights to use, copy, modify, merge, publish,
distribute, sublicense, and/or sell copies of the Software, and to
permit persons to whom the Software is furnished to do so, subject to
the following conditions:

The above copyright notice and this permission notice shall be
included in all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND,
EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND
NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE
LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION
OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION
WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
```

## WebSockets

A terminal on a host goes over a WebSocket. meshi's side of it is the Go
module `github.com/coder/websocket` (v1.8.17), which needs no other module.
The `meshi` binary contains it. It has the ISC licence.
Source: <https://github.com/coder/websocket>.

```text
Copyright (c) 2025 Coder

Permission to use, copy, modify, and distribute this software for any
purpose with or without fee is hereby granted, provided that the above
copyright notice and this permission notice appear in all copies.

THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.
```

## Cluster API

The tests of `internal/clusters` need the kinds Cluster and Machine of Cluster
API. `internal/clusters/testdata/cluster.x-k8s.io_clusters.yaml.gz` and
`cluster.x-k8s.io_machines.yaml.gz` are the two files of the same names in
`core/config/crd/bases` of its release v1.15.1 (SHA-256 of the texts
`de63e46097b6ea117578cd3bdf72f43aaf4aa12aa2f3e7a3fcd669185fa2ac43` and
`e933ec01c8bee03d13b2376cbfc7e64cfe86a1431da95b2f375184903a236e81`),
unchanged and compressed with `gzip -9 -n`. No build of meshi has them.
They are Copyright The Kubernetes Authors, under the Apache License 2.0, whose
text is in [LICENSE](LICENSE).
Source: <https://github.com/kubernetes-sigs/cluster-api>.

## Simple Icons

The marks on the sign-in buttons for GitHub, GitLab, Keycloak and Okta
(`ui/src/assets/providers/github.svg`, `gitlab.svg`, `keycloak.svg`,
`okta.svg`) are from Simple Icons, dedicated to the public domain under
CC0 1.0 Universal (<https://creativecommons.org/publicdomain/zero/1.0/>).
Source: <https://simpleicons.org/>.

The marks remain trademarks of their owners: GitHub of GitHub, Inc.,
GitLab of GitLab Inc., Keycloak of the Linux Foundation, Okta of Okta,
Inc. The Google and Microsoft marks (`google.svg`, `microsoft.svg`) are
not from Simple Icons; Google is a trademark of Google LLC and Microsoft
of Microsoft Corporation. meshi shows each mark only to name the
sign-in method.
