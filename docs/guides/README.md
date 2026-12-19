# `docs/guides/`

Long-form pages for the person **running** this project, not the person changing it. A guide explains a task end to end: what it is for, the commands in order, what each one needs beforehand, and what the output means.

## These are the pages checked hardest

A command printed here is copied and pasted. The cost of a wrong one is not a moment of confusion, it is an operator assuming they mistyped before assuming the guide is wrong - so the "A doc's claims are checkable" rules in the root `AGENTS.md` apply most strictly to this directory. Before changing a guide, run what it prints.

Where a page pins this project's own version - an image tag, a release archive's filename - it needs release-please annotations *and* an entry in the release-please config, or it goes stale on the next release. [`docs/AGENTS.md`](../AGENTS.md) has the exact form, including why the per-line marker is the wrong one to use inside a fenced block.

## What does not belong here

Anything a contributor needs and an operator does not: build flags, test harness setup, release mechanics. That is [`docs/dev/`](../dev/README.md). Decisions and their tradeoffs are [`docs/agent/`](../agent/README.md).
