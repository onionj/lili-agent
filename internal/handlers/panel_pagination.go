package handlers

import (
	"math"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/web/templates"
)

const panelPageSize = 24

func panelPage(c *gin.Context) (templates.PanelPage, int) {
	number, err := strconv.Atoi(c.Query("page"))
	if err != nil || number < 1 || number > math.MaxInt/panelPageSize {
		number = 1
	}
	query := strings.TrimSpace(c.Query("q"))
	if len(query) > 200 {
		runes := []rune(query)
		query = string(runes[:min(len(runes), 200)])
	}
	return templates.PanelPage{Number: number, Query: query}, (number - 1) * panelPageSize
}

func trimPanelPage[T any](items []T, page *templates.PanelPage) []T {
	page.HasNext = len(items) > panelPageSize
	return items[:min(len(items), panelPageSize)]
}

func countPanelPage(page *templates.PanelPage, total int) int {
	page.Total = total
	page.Last = max(0, total-1)/panelPageSize + 1
	page.Number = min(page.Number, page.Last)
	page.HasNext = page.Number < page.Last
	return (page.Number - 1) * panelPageSize
}
