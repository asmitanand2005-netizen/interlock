package pg

import (
	"reflect"
	"testing"
)

func TestParseDeadlock(t *testing.T) {
	detail := "Process 81 waits for AccessExclusiveLock on relation 16385 of database 16384; blocked by process 82.\n" +
		"Process 82 waits for ShareLock on transaction 745; blocked by process 81.\n" +
		"Process 83 waits for ExclusiveLock on tuple (0,1) of relation 16385 of database 16384; blocked by process 81.\n" +
		"Process 84 waits for ShareLock on virtual transaction 3/12; blocked by process 81.\n" +
		"something else entirely"
	want := []DeadlockWait{
		{PID: 81, Blocker: 82, Mode: "AccessExclusiveLock", LockType: "relation", RelOID: 16385},
		{PID: 82, Blocker: 81, Mode: "ShareLock", LockType: "transactionid"},
		{PID: 83, Blocker: 81, Mode: "ExclusiveLock", LockType: "tuple"},
		{PID: 84, Blocker: 81, Mode: "ShareLock", LockType: "virtualxid"},
	}
	if got := ParseDeadlock(detail); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if got := ParseDeadlock("Prozess 81 wartet auf ..."); got != nil {
		t.Fatalf("a translated message should yield nothing, got %+v", got)
	}
}
