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
licence asks to be shown with the build.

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
