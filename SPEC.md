# Reverberations — Explain which Go tests to run after a diff

## Problem Statement

When I change a function in a Go repository, its own package tests can pass while a caller in another package breaks. Running the entire suite gives me broader feedback, but it can slow down iteration. I want a quick first pass that tells me which checks to run, why they matter, and where the analysis has gaps.

## Solution

Build a local CLI that compares two Git revisions in a single Go module. It maps edited lines to Go declarations, follows dependencies to affected callers and tests, and prints commands with reasons. A developer can use that plan for fast feedback and still run the full suite as their final check.

The first demo changes discount rounding in a pricing package. The pricing package tests pass, but a checkout test fails because the invoice total changes. Reverberations should recommend that checkout test and show the chain from the test to the edited function.

## User Stories

1. As a developer, I want to choose a base and head revision, so that I can analyze the exact change I intend to review.
2. As a developer, I want the report to identify the revisions analyzed, so that I can reproduce a plan.
3. As a developer, I want changed lines mapped to named Go declarations, so that I can understand the change at the level of functions, methods, and types.
4. As a developer, I want removed declarations identified from the base revision, so that deletions can still explain downstream impact.
5. As a developer, I want newly added declarations identified from the head revision, so that new behavior can appear in the plan.
6. As a developer, I want calls resolved to their actual declarations, so that unrelated functions with the same name do not appear as affected.
7. As a developer, I want caller chains to cross package boundaries, so that changes to shared code surface downstream checks.
8. As a developer, I want the report to distinguish edited declarations from affected callers, so that I can see where the change started.
9. As a developer, I want a specific test command when the analysis links a test to my change, so that I can get quick feedback.
10. As a developer, I want a dependency chain beside each targeted check, so that I can see why it was selected.
11. As a developer, I want a test recommended once even when several paths lead to it, so that I can read and execute the plan easily.
12. As a developer, I want a package-level check when the analysis lacks a specific test link, so that I still have a useful starting point.
13. As a developer, I want unresolved analysis called out, so that I can decide when to run broader checks.
14. As a developer, I want changed tests recommended directly when they still exist, so that I can verify edits to test behavior.
15. As a developer, I want an explicit result for an empty diff, so that I can tell the command completed.
16. As a developer, I want invalid revisions and analysis failures reported clearly, so that I can fix the input before relying on the plan.
17. As a developer, I want repeatable output for the same revisions and build configuration, so that I can compare plans.
18. As a learner building Reverberations, I want a small, reproducible regression demo, so that I can explain each step from edited line to failing downstream test.
19. As a maintainer evaluating the tool, I want to compare selected checks with changed-package checks and the full suite, so that I can measure missed failures and the cost of analysis.

## Implementation Decisions

- Start with committed revisions in one Go module. Resolve the supplied revisions to commits and analyze those snapshots without modifying the user's checkout.
- Use Go syntax and type information. Syntax provides declaration locations. Type information connects statically resolvable calls to the correct function or method and resolves direct references to changed types.
- Keep the revision indexes in memory. Use both sides of the diff to map added, edited, and removed lines. Follow reverse dependency links transitively, stopping at already visited declarations so cycles terminate.
- Use head-revision tests for runnable recommendations. Use base-side links as evidence when edits remove declarations or dependencies, then check whether the corresponding test or package still exists at head.
- Print each selected check once with at least one evidence path or a package-level fallback reason. Keep output ordering deterministic.
- Use package-level checks for affected packages with no specific test link. For changes with no meaningful package mapping or analysis gaps that prevent a reliable package selection, explain the gap and suggest broader verification. Describe checks as recommendations and never infer that tests ran.
- Start with the active Go build configuration. Surface unsupported or unresolved cases such as interface dispatch and files outside that configuration when encountered. Analysis errors must be visible even if a broader check can still be suggested.

## Testing Decisions

- Use one primary seam, the public CLI, against temporary Git repositories. This exercises revision handling, declaration mapping, dependency analysis, and planning together. Assert observable output, commands, evidence, and exit behavior. The empty workspace has no existing test conventions.
- For the main acceptance case, verify that the base passes the full suite, the changed pricing package still passes at head, and the CLI recommends a checkout test that fails at head. Assert that the plan explains the chain from checkout to pricing.
- Cover additions and deletions, same-named declarations in different packages, callers several steps away, dependency cycles, changed tests, duplicate paths, package fallback, empty diffs, invalid revisions, and incomplete analysis. Check repeatability and confirm the checkout stays intact.
- Evaluate a small sample of real changes after the demo works. Compare failures found by the plan, changed-package checks, and the full suite. Record missed failures, selected scope, and elapsed time including analysis. Treat results as evidence for the sampled changes.

## Out of Scope

- Editing source, running recommended checks from the CLI, Docker execution, and CI integration.
- Persistent PostgreSQL indexing, Tree-sitter integration, OpenTelemetry tracing, and MCP exposure.
- Other languages, multi-module workspaces, and uncommitted changes.
- Complete dependency inference through runtime dispatch or reflection, and any guarantee that the plan replaces the full suite.

## Further Notes

Go is the proposed first language because its type information lets the project focus early on dependency resolution. A second language would give Tree-sitter a clear use case. Measure indexing cost before deciding whether persistence is worth adding.

Build the demo in three increments. First identify the edited declaration, then show a cross-package caller, then connect that caller to a test the developer can run.
