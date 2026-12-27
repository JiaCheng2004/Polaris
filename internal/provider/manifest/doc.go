// Package manifest loads operation-scoped provider support claims, verifies
// certification evidence, and evaluates routing eligibility deterministically.
// Certification is fail-closed: unverifiable declarations are retained for
// inspection as quarantined profiles but are never treated as certified.
package manifest
