package main

import (
	"github.com/Hello-CTF/NexTerm/internal/app/production"
	"github.com/Hello-CTF/NexTerm/internal/diagcapture"
)

// lifecycleTargets lets several services follow the app between foreground and background.
type lifecycleTargets []backgroundTarget

func (t lifecycleTargets) SetBackground(background bool) {
	for _, target := range t {
		target.SetBackground(background)
	}
}

func mobileLifecycleTargets(services production.ProductionServices) lifecycleTargets {
	targets := lifecycleTargets{captureCheckpoint{}}
	if services.DevicePaths != nil {
		targets = append(targets, services.DevicePaths)
	}
	if services.Sync != nil {
		targets = append(targets, services.Sync)
	}
	if services.Sessions != nil {
		targets = append(targets, services.Sessions)
	}
	return targets
}

// captureCheckpoint saves the state of a diagnostic recording before the system may end the app in the background.
type captureCheckpoint struct{}

func (captureCheckpoint) SetBackground(background bool) {
	if capture := diagcapture.Active(); background && capture != nil {
		capture.Checkpoint()
	}
}
