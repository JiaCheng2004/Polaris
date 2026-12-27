#!/usr/bin/env bash
# Runs all tests with the race detector, and fails if together they reach less than COVERAGE_MIN
# percent of the statements. To see what they miss: go tool cover -html=coverage.out
source "$(dirname "$0")/lib.sh"

mkdir "$work/coverage"
go test -count=1 -race -cover -coverpkg=./cmd/...,./internal/...,./pkg/... ./... -args -test.gocoverdir="$work/coverage"
go tool covdata textfmt -i="$work/coverage" -o coverage.out
total="$(go tool cover -func=coverage.out | awk '$1 == "total:" { sub("%", "", $3); print $3 }')"
echo "The tests cover ${total:?go tool cover printed no total}% (minimum $COVERAGE_MIN%)."
awk -v actual="$total" -v minimum="$COVERAGE_MIN" 'BEGIN { exit actual + 0 < minimum + 0 }' ||
  fail "That is too little."
