//go:build linux || darwin

package state

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// limitFileSize makes every write past bytes fail in this process, as a full
// disk or a quota does. Go ignores the signal that comes with the refusal, so
// the write returns an error.
func limitFileSize(bytes int64) (func() error, error) {
	var original syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
		return nil, err
	}
	limited := original
	limited.Cur = min(original.Cur, uint64(bytes))
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limited); err != nil {
		return nil, err
	}
	return func() error { return syscall.Setrlimit(syscall.RLIMIT_FSIZE, &original) }, nil
}

// The request tables need pages the older store does not have. On a full
// disk they cannot be written; a process that meets that must open the store
// as an older version does, and say that its request functions do not work.
func TestAStoreOnAFullDiskOpensAsBeforeWithoutTheRequestTables(t *testing.T) {
	path := fencePath(t)
	writeOlderStore(t, path, "")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	// Leave one page of headroom for the legacy rollback journal. The two
	// request tables still cannot fit, and the legacy database must not grow.
	full := startFenceProcess(t, path, fenceHelperFileLimit+"="+strconv.FormatInt(before.Size()+4096, 10))
	if reply := full.call("list"); reply != "libraries /music/library" {
		t.Fatalf("an older store on a full disk: %q", reply)
	}
	for _, command := range []string{"start 1", "close " + fenceID(RequestEpoch{1}, 1).String() + " 1", "seal 1"} {
		if reply := full.call("%s", command); !strings.HasPrefix(reply, "error request store ") {
			t.Fatalf("%q on a full disk: %q", command, reply)
		}
	}
	// What worked before still works afterwards, changes included.
	if reply := full.call("remember /music/second"); reply != "remembered" {
		t.Fatalf("a change to an older store on a full disk: %q", reply)
	}
	if reply := full.call("list"); reply != "libraries /music/library,/music/second" {
		t.Fatalf("after failed request calls: %q", reply)
	}
	if err = full.Stop(); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(path); err != nil || after.Size() != before.Size() {
		t.Fatalf("the store grew from %d bytes: %v %v", before.Size(), after, err)
	}
	if tables := requestTables(t, path); tables != 0 {
		t.Fatalf("%d request tables in a store that could not take them", tables)
	}

	// With room again the next open adds the tables, and nothing was lost.
	roomy := startFenceProcess(t, path)
	if reply := roomy.call("start 1"); !strings.HasPrefix(reply, "epoch ") {
		t.Fatalf("the store with room again: %q", reply)
	}
	if reply := roomy.call("list"); reply != "libraries /music/library,/music/second" {
		t.Fatalf("the libraries after the tables were added: %q", reply)
	}
}
