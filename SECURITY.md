# Security policy

## Reporting a vulnerability

Please report vulnerabilities privately through GitHub:
[Report a vulnerability](https://github.com/Pnakoryn/mimamori/security/advisories/new)
(the repository's **Security** tab, **Report a vulnerability**). Do not open a public issue.

Include what is affected (version or commit), how to reproduce it, and what an attacker gains.
You get an answer within a week. Fixes are released as a new version, and the advisory is
published once the release is out.

## Supported versions

Only the latest release gets security fixes.

## Scope

mimamori is meant to run on a home network for one owner. In scope, among others:

- authentication and token scopes of the web UI, the REST API and the agent endpoint (MCP);
- anything an uploader or indexer controls (release titles, file names, torrent metadata) reaching
  the UI, the logs, the file system or an agent as anything other than data;
- cross-site requests from a browser against the web UI.

Out of scope: attacks that need a shell on the host, write access to the data folder or the
config file, or control of the download client.
