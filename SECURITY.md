# Security

## Supported versions

This repository is a pre-release preview. There is no supported release line. A Git tag, candidate bundle, Docker image, or Demo build is not a security-supported release.

## Reporting a vulnerability

Open the repository's [Security and quality tab](https://github.com/avaargsh/compute-control-panel/security). If GitHub shows **Report a vulnerability**, use that option to submit a private report. The button depends on the repository setting; this policy does not enable it.

GitHub documents that flow in [Privately reporting a security vulnerability](https://docs.github.com/code-security/security-advisories/guidance-on-reporting-and-writing-information-about-vulnerabilities/privately-reporting-a-security-vulnerability).

Do not open a public issue, pull request, or discussion for a suspected vulnerability. Do not post exploit details, proof-of-concept steps, or crash inputs in any public place. Do not paste credentials, DATABASE_URL passwords, kubeconfigs, or tokens.

If that private form is unavailable, do not switch to a public issue. This project does not currently list another verified private reporting channel.

Non-security product problems with the Demo or the authenticated read-only Live Console can use `.github/ISSUE_TEMPLATE/bug_report.yml` for `make demo`, `cmd/ccp-demo`, the Docker image built from `Dockerfile`, the native Linux candidate from `make package`, the embedded React preview, and `cmd/migrate`. Never include real tenant identifiers or credentials. Guides: `docs/product/DEMO-CONSOLE-QUICKSTART.md`, `docs/operations/docker-demo.md`, `docs/operations/CANDIDATE-BUNDLE.md`, and `docs/operations/REACT-PREVIEW-BUNDLE.md`. Nothing in this repository asserts physical GPU readiness.
