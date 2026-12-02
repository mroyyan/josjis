package actions

import "testing"

func TestNetTotalsSkipLoopbackAndBridges(t *testing.T) {
	in := "Inter-|   Receive\n face |bytes packets errs drop fifo frame compressed multicast|bytes packets\n" +
		"    lo: 1000 1 0 0 0 0 0 0 1000 1 0 0 0 0 0 0\n" +
		"  eth0: 500 5 0 0 0 0 0 0 700 7 0 0 0 0 0 0\n" +
		"docker0: 9 1 0 0 0 0 0 0 9 1 0 0 0 0 0 0\n" +
		"  junk: x\n"
	rx, tx := netTotals([]byte(in))
	if rx != 500 || tx != 700 {
		t.Fatalf("%d %d", rx, tx)
	}
}
