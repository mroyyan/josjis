package actions

import "testing"

func TestServerAddressesPickTheAddressOnTheDefaultRoute(t *testing.T) {
	trie := `Main:
  +-- 0.0.0.0/0 3 0 5
     |-- 0.0.0.0
        /0 universe UNICAST
     +-- 10.0.2.0/24 2 0 2
        |-- 10.0.2.0
           /32 link BROADCAST
        |-- 10.0.2.15
           /32 host LOCAL
        |-- 10.0.2.255
           /32 link BROADCAST
     +-- 127.0.0.0/8 2 0 2
        |-- 127.0.0.1
           /32 host LOCAL
     |-- 172.17.0.1
        /32 host LOCAL
     |-- 203.0.113.7
        /32 host LOCAL
Local:
  |-- 10.0.2.15
     /32 host LOCAL
`
	route := "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"ens3\t00000000\t0202000A\t0003\t0\t0\t100\t00000000\t0\t0\t0\n" +
		"ens3\t0002000A\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n" +
		"docker0\t000011AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n"
	primary, all := serverAddresses([]byte(trie), []byte(route))
	if primary != "10.0.2.15" {
		t.Fatalf("primary %q", primary)
	}
	if len(all) != 3 || all[0] != "10.0.2.15" || all[1] != "172.17.0.1" || all[2] != "203.0.113.7" {
		t.Fatalf("all %v", all)
	}
	for _, in := range [][2]string{{"", ""}, {"garbage", "garbage"}, {"|-- 999.1.1.1\n/32 host LOCAL\n", ""}} {
		if p, a := serverAddresses([]byte(in[0]), []byte(in[1])); p != "" || a != nil {
			t.Errorf("%q gave %q %v", in[0], p, a)
		}
	}
	// Without a route table the first local address is used.
	if p, _ := serverAddresses([]byte(trie), nil); p != "10.0.2.15" {
		t.Fatalf("fallback %q", p)
	}
}
