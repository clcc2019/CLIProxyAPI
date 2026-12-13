package redisqueue

import "testing"

func TestEnqueueRetainsEventWhenLastSubscriberOverflows(t *testing.T) {
	withEnabledQueue(t, func() {
		events, stop := global.subscribe(1, nil)
		defer stop()
		Enqueue([]byte("first"))
		Enqueue([]byte("overflow"))
		if string(<-events) != "first" {
			t.Fatal("first event missing")
		}
		if _, open := <-events; open {
			t.Fatal("slow subscriber was not closed")
		}
		retained := PopOldest(2)
		if len(retained) != 1 || string(retained[0]) != "overflow" {
			t.Fatalf("overflow was lost: %q", retained)
		}
	})
}

func TestEnqueueSkipsFallbackWhenAnotherSubscriberAccepts(t *testing.T) {
	withEnabledQueue(t, func() {
		_, stopSlow := global.subscribe(1, nil)
		defer stopSlow()
		fast, stopFast := global.subscribe(2, nil)
		defer stopFast()
		Enqueue([]byte("first"))
		Enqueue([]byte("second"))
		if string(<-fast) != "first" || string(<-fast) != "second" {
			t.Fatal("healthy subscriber lost events")
		}
		if retained := PopOldest(2); len(retained) != 0 {
			t.Fatalf("broadcast duplicated into queue: %q", retained)
		}
	})
}
