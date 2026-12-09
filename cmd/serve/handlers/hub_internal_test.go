package handlers

import (
	"testing"
)

func TestHubCoalescesTopics(t *testing.T) {
	h := newHub()
	sub, cancel := h.subscribe(topicAll)
	defer cancel()

	h.publish(topicPosts)
	h.publish(topicState)
	h.publish(topicPosts)

	select {
	case <-sub.wake:
	default:
		t.Fatal("a publish did not wake the subscriber")
	}
	if got := sub.take(); got != topicPosts|topicState {
		t.Fatalf("topics = %b, want posts and state", got)
	}
	if got := sub.take(); got != 0 {
		t.Fatalf("topics after take = %b, want none", got)
	}

	cancel()
	if len(h.subs) != 0 {
		t.Fatal("cancel left the subscriber in the hub")
	}
	h.publish(topicAll)
	if got := sub.take(); got != 0 {
		t.Fatal("a cancelled subscriber still receives topics")
	}
}

// A play stream does not ask for drafts, so a streaming round many times a
// second never wakes it.
func TestHubWakesOnlyForWantedTopics(t *testing.T) {
	h := newHub()
	play, cancelPlay := h.subscribe(topicAll)
	defer cancelPlay()
	admin, cancelAdmin := h.subscribe(topicAll | topicDraft)
	defer cancelAdmin()

	h.publish(topicDraft)

	select {
	case <-play.wake:
		t.Fatal("a draft woke a play stream")
	default:
	}
	select {
	case <-admin.wake:
	default:
		t.Fatal("a draft did not wake the admin stream")
	}
	if got := admin.take(); got != topicDraft {
		t.Fatalf("admin topics = %b, want the draft", got)
	}
}
