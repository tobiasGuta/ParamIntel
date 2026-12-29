# Security Policy

## Reporting a Vulnerability

If you discover a security vulnerability in ParamIntel, please report it privately through GitHub Security Advisories:

https://github.com/tobiasGuta/ParamIntel/security/advisories/new

Please do **not** open a public GitHub issue for security vulnerabilities.

Include, if possible:

- a clear description of the issue and its potential impact;
- steps to reproduce or a minimal proof of concept;
- the affected version or commit SHA.

## Supported Versions

Security fixes are applied to the latest release on the `main` branch.

| Version | Supported |
| --- | --- |
| `0.11.x` / `main` | Yes |
| `< 0.11.0` | No |

## Scope

ParamIntel is a local CLI tool for authorized web security testing and bug bounty research. In-scope security issues include:

- memory or resource exhaustion from crafted HTTP responses, OpenAPI documents, or request files;
- secret, credential, or PII leakage through reports, logs, errors, or optional AI provider requests;
- bypasses of safety guards (such as `-allow-state-changing`, `-openapi-untrusted`, or host/scheme validation).

## Responsible Use

Use ParamIntel only against systems you own or have explicit authorization to test. Keep captured requests, responses, cookies, tokens, and private wordlists out of source control.
