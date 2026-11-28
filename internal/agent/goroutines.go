package agent

import (
	"runtime"
	"strings"
)

// WorkerBreakdown represents a categorized group of background goroutines
type WorkerBreakdown struct {
	Name        string `json:"name"`
	Count       int    `json:"count"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
}

// GetWorkerBreakdown inspects running goroutines and categorizes them into friendly background worker groups
func GetWorkerBreakdown() []WorkerBreakdown {
	buf := make([]byte, 32768)
	n := runtime.Stack(buf, true)
	stackStr := string(buf[:n])

	stacks := strings.Split(stackStr, "\n\n")

	var httpCount, telegramCount, schedulerCount, agentCount, runtimeCount int

	for _, s := range stacks {
		sLower := strings.ToLower(s)
		if strings.Contains(sLower, "telegram") {
			telegramCount++
		} else if strings.Contains(sLower, "scheduler") {
			schedulerCount++
		} else if strings.Contains(sLower, "net/http") || strings.Contains(sLower, "gin") {
			httpCount++
		} else if strings.Contains(sLower, "agent.go") || strings.Contains(sLower, "processstream") {
			agentCount++
		} else {
			runtimeCount++
		}
	}

	var workers []WorkerBreakdown
	if httpCount > 0 {
		workers = append(workers, WorkerBreakdown{
			Name:        "HTTP Server & Panel",
			Count:       httpCount,
			Description: "Web panel routes, HTMX swaps & SSE telemetry",
			Icon:        "🌐",
		})
	}
	if telegramCount > 0 {
		workers = append(workers, WorkerBreakdown{
			Name:        "Telegram Poller",
			Count:       telegramCount,
			Description: "Long-polling Telegram API & bot dispatch",
			Icon:        "📱",
		})
	}
	if schedulerCount > 0 {
		workers = append(workers, WorkerBreakdown{
			Name:        "Task Scheduler",
			Count:       schedulerCount,
			Description: "1-second tick loop for reminders & cron jobs",
			Icon:        "⏰",
		})
	}
	if agentCount > 0 {
		workers = append(workers, WorkerBreakdown{
			Name:        "Agent Tool Workers",
			Count:       agentCount,
			Description: "Active ReAct loop and subprocess execution",
			Icon:        "🤖",
		})
	}
	if runtimeCount > 0 {
		workers = append(workers, WorkerBreakdown{
			Name:        "Go Runtime & GC",
			Count:       runtimeCount,
			Description: "Memory garbage collector, timers & sysmon",
			Icon:        "⚙️",
		})
	}

	return workers
}
