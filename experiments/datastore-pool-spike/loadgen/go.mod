// A module of its own, so the spike's standard-library-only load generator is not part of the
// controller module (its build, vet and lint). Build it with: cd loadgen && go build .
module loadgen

go 1.26
