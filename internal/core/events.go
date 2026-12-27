package core

import "github.com/thanksloving/starriver"

func NotifyStart(events starriver.EventHandler, dc starriver.DataContext, status starriver.PipelineStatus) {
	if events == nil {
		return
	}
	if status == starriver.PipelineStatusBlocked {
		events.OnResume(dc)
	} else {
		events.OnStart(dc)
	}
}

func NotifyEnd(events starriver.EventHandler, dc starriver.DataContext, status starriver.PipelineStatus) {
	if events == nil {
		return
	}
	if status == starriver.PipelineStatusBlocked {
		events.OnBlocked(dc)
	} else {
		events.OnEnd(dc)
	}
}
