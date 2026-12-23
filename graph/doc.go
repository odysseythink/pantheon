// Package graph provides an append-only proposition and argument-chain ledger,
// deterministic merging and derived views, and a prompt-agnostic three-stage
// extraction pipeline (extractor, auditor, deterministic merger) on top of
// harness adk.
//
// The package models argumentative structure between propositions, which is
// complementary to pantheon/memory (concerned with recall and retrieval). It
// contains no domain or teaching prompts: all extraction prompts are supplied
// by the caller through Prompts, and proposition IDs, argument IDs and source
// provenance points are assigned deterministically by code rather than by LLMs.
package graph
