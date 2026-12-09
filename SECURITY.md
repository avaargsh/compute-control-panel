# Security

## Supported versions

This repository is a pre-release preview. There is no supported release line. A Git tag, candidate bundle, Docker image, or Demo build is not a security-supported release.

## Reporting a vulnerability

Report a vulnerability privately through GitHub private vulnerability reporting. On this repository, open the [Security tab](https://github.com/avaargsh/compute-control-panel/security) and choose **Report a vulnerability**:

https://github.com/avaargsh/compute-control-panel/security/advisories/new

GitHub documents that flow in [Privately reporting a security vulnerability](https://docs.github.com/code-security/security-advisories/guidance-on-reporting-and-writing-information-about-vulnerabilities/privately-reporting-a-security-vulnerability).

Do not open a public issue, pull request, or discussion for a suspected vulnerability. Do not post exploit details, proof-of-concept steps, or crash inputs in any public place. Do not paste credentials, DATABASE_URL passwords, kubeconfigs, or tokens.

If that private form is unavailable, do not switch to a public issue. This project does not list a security email address.

Product problems with the synthetic localhost Demo are not vulnerability reports. Use `.github/ISSUE_TEMPLATE/bug_report.yml` for `make demo`, `cmd/ccp-demo`, the Docker image built from `Dockerfile`, the native Linux candidate from `make package`, and `cmd/migrate`. Guides: `docs/product/DEMO-CONSOLE-QUICKSTART.md`, `docs/operations/docker-demo.md`, and `docs/operations/CANDIDATE-BUNDLE.md`. Nothing in this repository asserts physical GPU readiness.
