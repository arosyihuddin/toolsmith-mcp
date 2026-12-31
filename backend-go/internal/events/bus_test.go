package events

import "testing"

func TestBrainChangePublishesBrainAndDashboardEvents(t *testing.T) {
	bus := New()
	brain, stopBrain := bus.SubscribeBrain()
	defer stopBrain()
	dashboard, stopDashboard := bus.SubscribeDashboard()
	defer stopDashboard()
	change := BrainChange{Project: "project-1", Brain: "brain-1", Origin: "replica-1", Source: "remote"}
	bus.PublishBrain(change)
	if got := <-brain; got != change {
		t.Fatalf("brain event = %#v, want %#v", got, change)
	}
	got := <-dashboard
	if got.Type != "brain.updated" {
		t.Fatalf("dashboard event type = %q", got.Type)
	}
}

func TestShutdownSignalsLongLivedStreams(t *testing.T) {
	bus := New()
	select {
	case <-bus.Done():
		t.Fatal("shutdown channel should be open initially")
	default:
	}
	bus.Shutdown()
	select {
	case <-bus.Done():
	default:
		t.Fatal("shutdown signal was not broadcast")
	}
	// Shutdown is idempotent.
	bus.Shutdown()
}
