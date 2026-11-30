# Security policy

## Reporting a vulnerability

**Please do not report security vulnerabilities through public GitHub issues.**

Report them privately via one of:

- GitHub's [private vulnerability reporting](https://docs.github.com/en/code-security/security-advisories/guidance-on-reporting-and-writing-information-about-vulnerabilities/privately-reporting-a-security-vulnerability)
  ("Report a vulnerability" under the **Security** tab), or
- email **security@flanj.io**.

Please include a description of the issue and its impact, steps to reproduce, the affected commit, and
any suggested mitigation.

We will acknowledge your report within **3 business days** and aim to provide a remediation timeline
within **10 business days**. Please give us a reasonable window to fix it before public disclosure. We
are happy to credit you in the advisory unless you prefer to remain anonymous.

## Scope

This repository accepts URLs from strangers (the submission form) and fetches servers daily from GitHub
Actions with credentials held in Actions secrets. In scope, among others:

- any way to make the probe or the daily fetch connect to a private, loopback or link-local address, or
  to bypass the URL policy in `internal/probe/harden.go`;
- any path by which a credential, an error body or a response body that should stay on the runner
  reaches a commit, an issue comment, an artifact or the published site;
- any way for issue text to change what the submission workflow runs or commits.

The servers watched here are third-party. A vulnerability in one of them belongs with its operator.
