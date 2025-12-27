package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sync"
	"time"
)

const (
	BaseURL    = "https://api.brototype.com/tool/api/review"
	PageSize   = 50
	MaxWorkers = 5
)

/* 🔐 HEADERS */
var headers = map[string]string{
	"Authorization": "Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJpZCI6ImIxODcxZDA5LTNmMDYtNDg4Zi04MDY5LTNkZTkxZTU1MmRkMyIsInJvbGUiOiJTdHVkZW50IEV4Y2VsbGVuY2UgRXhlY3V0aXZlIiwibW9iaWxlIjoiKzkxLTk4NDY0MzE5MTMiLCJpYXQiOjE3NjY3MjA3NTEsImV4cCI6MTc2Njc2Mzk1MX0.Z5bE31_-Bbu86xpEbBEAAQhkXtr0LncREAnWvmGal2w",
	"x-transaction-id": "45fe69e8-a081-4488-984b-f0c3aa9675d4",
	"Accept":          "application/json",
	"User-Agent":      "Mozilla/5.0",
}

/* 🧩 STRUCTS */
type ApiResponse struct {
	Data []Review `json:"data"`
}

type Review struct {
	Record     *string `json:"record"`
	ModifiedOn string  `json:"modifiedOn"`
}

/* ✅ TODAY CHECK */
func isToday(dateStr string) bool {
	t, err := time.Parse(time.RFC3339, dateStr)
	if err != nil {
		return false
	}
	now := time.Now()
	y1, m1, d1 := t.Date()
	y2, m2, d2 := now.Date()
	return y1 == y2 && m1 == m2 && d1 == d2
}

/* 🔗 REGEX TO EXTRACT TL;DV URL */
var tldvRegex = regexp.MustCompile(`https://tldv\.io/app/meetings/[a-zA-Z0-9]+/?`)

/* 🔁 FETCH PAGE */
func fetchPage(offset int) ([]Review, error) {
	url := fmt.Sprintf(
		"%s?offset=%d&pageSize=%d&avoidReviewType=4,5,7,9&searchKey=&reviewStageCode=3&avoidReviewBadges=8",
		BaseURL, offset, PageSize,
	)

	req, _ := http.NewRequest("GET", url, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)

	var apiResp ApiResponse
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return nil, err
	}

	return apiResp.Data, nil
}

func main() {
	fmt.Println("🚀 Fetching TODAY’s clean tldv records...")

	var (
		offset  = 0
		wg      sync.WaitGroup
		mu      sync.Mutex
		records []string
		stop    = false
	)

	sem := make(chan struct{}, MaxWorkers)

	for !stop {
		wg.Add(1)
		sem <- struct{}{}

		currentOffset := offset

		go func() {
			defer wg.Done()
			defer func() { <-sem }()

			fmt.Printf("📦 Fetching offset %d\n", currentOffset)

			data, err := fetchPage(currentOffset)
			if err != nil || len(data) == 0 {
				stop = true
				return
			}

			foundToday := 0

			for _, r := range data {
				if r.Record == nil || r.ModifiedOn == "" || !isToday(r.ModifiedOn) {
					continue
				}

				match := tldvRegex.FindString(*r.Record)
				if match != "" {
					mu.Lock()
					records = append(records, match)
					mu.Unlock()
					foundToday++
				}
			}

			if foundToday == 0 {
				stop = true
			}
		}()

		offset += PageSize
	}

	wg.Wait()

	/* 🧾 WRITE JSON LINES */
	file, _ := os.Create("tldv_records_today.jsonl")
	defer file.Close()

	writer := bufio.NewWriter(file)
	for _, r := range records {
		obj := map[string]string{"record": r}
		line, _ := json.Marshal(obj)
		writer.WriteString(string(line) + "\n")
	}
	writer.Flush()

	fmt.Printf("✅ Saved %d clean tldv records\n", len(records))
	fmt.Println("📁 File: tldv_records_today.jsonl")
}
