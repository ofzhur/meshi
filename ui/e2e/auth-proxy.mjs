// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The test proxy of auth-proxy.spec.ts: an authenticating proxy as
// oauth2-proxy is one, without the sign-in. It forwards every request to
// meshi in auth mode none, names the person in the proxy user header
// (dropping any such header the browser sent), and adds an Authorization
// header of its own, as a proxy that passes its token on does. meshi must
// still ask unsafe requests for X-Meshi-CSRF.
//
//   node e2e/auth-proxy.mjs <listen port> <meshi port> <header> <person> <authorization>

import http from 'node:http';

const [listen, target, header, person, authorization] = process.argv.slice(2);
if (!listen || !target || !header || !person || !authorization) {
  console.error('usage: node e2e/auth-proxy.mjs <listen port> <meshi port> <header> <person> <authorization>');
  process.exit(2);
}

const server = http.createServer((req, res) => {
  const headers = { ...req.headers };
  delete headers[header.toLowerCase()];
  headers[header.toLowerCase()] = person;
  headers.authorization = authorization;
  const upstream = http.request(
    { host: '127.0.0.1', port: Number(target), method: req.method, path: req.url, headers },
    (answer) => {
      res.writeHead(answer.statusCode ?? 502, answer.headers);
      answer.pipe(res);
    },
  );
  upstream.on('error', (err) => {
    if (!res.headersSent) res.writeHead(502, { 'Content-Type': 'text/plain' });
    res.end(`the test proxy cannot reach meshi: ${err.message}\n`);
  });
  req.pipe(upstream);
});

server.listen(Number(listen), '127.0.0.1', () => {
  console.log(`test proxy on http://127.0.0.1:${listen}, in front of meshi on port ${target}`);
});

// Event streams stay open: end them, then stop.
const stop = () => {
  server.closeAllConnections();
  server.close(() => process.exit(0));
};
process.on('SIGTERM', stop);
process.on('SIGINT', stop);
