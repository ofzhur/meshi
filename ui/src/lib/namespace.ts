// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useCallback, useContext } from 'react';
import { useLocation, useNavigate, useSearchParams } from 'react-router';
import { AuthContext } from '../auth/auth-context';

/**
 * Says whether the UI shows namespaces (the API's info.multiNamespace):
 * meshi runs with --multi-namespace, watches several namespaces, or the
 * accounts, hosts and OS profiles one reads are in several. Otherwise
 * everything is in one namespace and the UI leaves it out: no switcher, no
 * namespace field, no namespace next to names. Host URLs keep the namespace.
 * Outside the signed-in app, and from a server that does not say, it is
 * true: namespaces are shown as before.
 */
export function useMultiNamespace(): boolean {
  const auth = useContext(AuthContext);
  return auth?.info.multiNamespace !== false;
}

/**
 * The namespace the lists show, in the URL (?namespace=): "" is all
 * namespaces. Changing it on a host's page goes back to the hosts list.
 * With one namespace (useMultiNamespace false) it is always "": an old
 * link's ?namespace= is ignored, so that it cannot narrow a list with no
 * switcher to undo it.
 */
export function useNamespace(): [string, (ns: string) => void] {
  const [params, setParams] = useSearchParams();
  const location = useLocation();
  const navigate = useNavigate();
  const multi = useMultiNamespace();
  const ns = multi ? (params.get('namespace') ?? '') : '';
  const set = useCallback(
    (v: string) => {
      if (location.pathname.startsWith('/hosts/')) {
        void navigate(withNamespace('/', v));
        return;
      }
      setParams((p) => {
        const n = new URLSearchParams(p);
        if (v) n.set('namespace', v);
        else n.delete('namespace');
        // Another namespace is another list: from its first page.
        n.delete('page');
        return n;
      });
    },
    [location.pathname, navigate, setParams],
  );
  return [ns, set];
}

/** A path with the namespace parameter. */
export function withNamespace(path: string, ns: string): string {
  return ns ? `${path}?namespace=${encodeURIComponent(ns)}` : path;
}

/** The path of a host's page. */
export function hostPath(h: { namespace: string; name: string }): string {
  return `/hosts/${encodeURIComponent(h.namespace)}/${encodeURIComponent(h.name)}`;
}

let lastHostsSearch = '';

/** Remembers the hosts list's query, so "back to hosts" returns to the same view. */
export function rememberHostsSearch(search: string): void {
  lastHostsSearch = search;
}

export function hostsListPath(): string {
  return `/${lastHostsSearch}`;
}
