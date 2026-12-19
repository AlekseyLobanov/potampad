// Package changeset applies CodeMirror ChangeSet JSON to canonical UTF-8
// documents. It translates UTF-16 boundaries, counts changed code points
// and produces portable history operations. Transport, storage and
// concurrent update ordering belong to the calling packages.
package changeset
