// Package history groups canonical edits without delaying their persistence.
// Storage owns the active group in the same transaction as the journal. The
// grouping rules consume server timestamps and accepted edit facts.
package history
