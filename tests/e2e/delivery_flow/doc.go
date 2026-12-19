// Package deliveryflow is the end-to-end acceptance of the flow 2.0 delivery playbooks (blueprint §8.3 V3, E2E-1..E2E-14):
// the real apa binary (test build), the built-in flow pack, and executors played by the test itself through Rig. Rig is
// also the driver of the flow crash drill in tests/crash (V1).
//
// Run (the Web front end must be built first, the real apa serve embeds it):
//
//	npm --prefix web ci && npm --prefix web run build
//	go test -tags e2e -count=1 ./tests/e2e/delivery_flow/...
package deliveryflow
