// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Where meshi comes from, for the footer and the sign-in page. Only these
// two: no contact address belongs in the UI.

/** meshi's repository. */
export const PROJECT_URL = 'https://github.com/ofzhur/meshi';

/** meshi's author. */
export const AUTHOR = 'Oleg Zhurko';

// A release tag: v1.2.3, or a pre-release such as v1.2.3-rc.1. Not what
// `git describe` makes between tags (v1.2.3-4-gabc1234) or of a changed
// tree (v1.2.3-dirty), nor "dev": those have no release.
const RELEASE_TAG = /^v\d+\.\d+\.\d+(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$/;

/** The GitHub release of a version, or null for a build that is not one. */
export function releaseURL(version: string): string | null {
  if (!RELEASE_TAG.test(version) || version.endsWith('-dirty')) return null;
  return `${PROJECT_URL}/releases/tag/${version}`;
}
