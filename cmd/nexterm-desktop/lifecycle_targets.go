package main

import "github.com/Hello-CTF/NexTerm/internal/app/production"

// lifecycleTargets lets several services follow the app between foreground and background.
type lifecycleTargets []backgroundTarget

func (t lifecycleTargets) SetBackground(background bool) {
	for _, target := range t {
		target.SetBackground(background)
	}
}

func mobileLifecycleTargets(services production.ProductionServices) lifecycleTargets {
	var targets lifecycleTargets
	if services.DevicePaths != nil {
		targets = append(targets, services.DevicePaths)
	}
	if services.Sync != nil {
		targets = append(targets, services.Sync)
	}
	return targets
}
