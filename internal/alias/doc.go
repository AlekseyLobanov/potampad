// Package alias normalizes user-provided room aliases and generates candidates
// from a versioned embedded dictionary. The storage transaction owns
// uniqueness and the room service owns the retry limit.
package alias
