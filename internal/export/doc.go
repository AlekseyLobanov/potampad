// Package export writes the portable PotamPad history format. It consumes an
// already consistent cut with portable UTF-16 changes. Installation-wide
// signing keys are loaded from explicit PEM paths and injected into writers.
// The package has no access to database connections or sessions.
package export
