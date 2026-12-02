# Disposable main ruleset acceptance probe

TEST ONLY. DO NOT MERGE. No product, migration, deployment, authorization, GPU or release changes.

Purpose: observe the existing `evidence` job fail on a deliberately incomplete PR declaration; after an administrator activates the owner-approved solo-maintainer main ruleset, verify that the failed required check actually blocks merging. Then amend only the PR declaration with truthful exact-head evidence, observe green checks and verify eligibility without merging. Close this disposable PR after evidence is recorded in #166.
