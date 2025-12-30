package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

const (
	BaseURL          = "https://api.brototype.com/tool/api/review"
	PageSize         = 50
	MaxAPIWorkers    = 5
	MaxFFmpegWorkers = 2

	UploadDelay     = 30 * time.Second
	MaxTelegramSize = int64(1900 * 1024 * 1024)
)

/* ================= TELEGRAM ENV ================= */

var (
	TelegramBotToken = os.Getenv("TELEGRAM_BOT_TOKEN")
	TelegramChatID   = os.Getenv("TELEGRAM_CHAT_ID")
)

/* ================= HEADERS ================= */

var headers = map[string]string{
	"Authorization":    "Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJpZCI6ImIxODcxZDA5LTNmMDYtNDg4Zi04MDY5LTNkZTkxZTU1MmRkMyIsInJvbGUiOiJTdHVkZW50IEV4Y2VsbGVuY2UgRXhlY3V0aXZlIiwibW9iaWxlIjoiKzkxLTk4NDY0MzE5MTMiLCJpYXQiOjE3NjY3MjA3NTEsImV4cCI6MTc2Njc2Mzk1MX0.Z5bE31_-Bbu86xpEbBEAAQhkXtr0LncREAnWvmGal2w",
	"x-transaction-id": "51b38d6d-6426-44bf-9a02-c61ad3aaa0b6",
	"Accept":           "application/json",
	"User-Agent":       "Mozilla/5.0",
}

/* ================= STRUCTS ================= */

type ApiResponse struct {
	Data []Review `json:"data"`
}

type Review struct {
	Record     *string `json:"record"`
	ModifiedOn string  `json:"modifiedOn"`
}

/* ================= REGEX ================= */

var (
	tldvRegex      = regexp.MustCompile(`https://tldv\.io/app/meetings/[a-zA-Z0-9]+/?`)
	meetingIDRegex = regexp.MustCompile(`meetings/([a-zA-Z0-9]+)`)
)

/* ================= UTIL ================= */

func isToday(dateStr string) bool {
	t, err := time.Parse(time.RFC3339, dateStr)
	if err != nil {
		return false
	}
	y1, m1, d1 := t.Date()
	y2, m2, d2 := time.Now().Date()
	return y1 == y2 && m1 == m2 && d1 == d2
}

func extractMeetingID(url string) string {
	m := meetingIDRegex.FindStringSubmatch(url)
	if len(m) > 1 {
		return m[1]
	}
	return ""
}

func playlistURL(id string) string {
	return fmt.Sprintf("https://gaia.tldv.io/v1/meetings/%s/playlist.m3u8", id)
}

/* ================= API FETCH ================= */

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
	return apiResp.Data, json.Unmarshal(body, &apiResp)
}

/* ================= FFMPEG ================= */

func downloadWithFFmpeg(meetingID string) error {
	os.MkdirAll("downloads", 0755)
	out := fmt.Sprintf("downloads/%s.mp4", meetingID)

	fmt.Println("⬇️ Downloading:", meetingID)

	cmd := exec.Command(
		"ffmpeg",
		"-y",
		"-loglevel", "error",
		"-i", playlistURL(meetingID),
		"-c", "copy",
		out,
	)
	return cmd.Run()
}

func compressVideo(input string) (string, error) {
	out := input + ".compressed.mp4"

	fmt.Println("🗜️ Compressing...")

	cmd := exec.Command(
		"ffmpeg",
		"-y",
		"-loglevel", "error",
		"-i", input,
		"-vcodec", "libx264",
		"-preset", "veryfast",
		"-crf", "28",
		"-acodec", "aac",
		"-b:a", "128k",
		out,
	)
	return out, cmd.Run()
}

func splitVideo(input string) ([]string, error) {
	fmt.Println("✂️ Splitting video...")

	pattern := input + ".part_%03d.mp4"

	cmd := exec.Command(
		"ffmpeg",
		"-y",
		"-loglevel", "error",
		"-i", input,
		"-c", "copy",
		"-map", "0",
		"-segment_time", "1200",
		"-f", "segment",
		pattern,
	)
	if err := cmd.Run(); err != nil {
		return nil, err
	}

	return filepath.Glob(input + ".part_*.mp4")
}

/* ================= PREPARE FILES ================= */

func prepareTelegramFiles(original string) ([]string, error) {
	info, _ := os.Stat(original)
	if info.Size() <= MaxTelegramSize {
		return []string{original}, nil
	}

	compressed, err := compressVideo(original)
	if err != nil {
		return nil, err
	}

	info, _ = os.Stat(compressed)
	if info.Size() <= MaxTelegramSize {
		return []string{compressed}, nil
	}

	return splitVideo(compressed)
}

/* ================= TELEGRAM ================= */

func uploadToTelegram(filePath, caption string) error {
	file, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer file.Close()

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)

	_ = writer.WriteField("chat_id", TelegramChatID)
	_ = writer.WriteField("caption", caption)

	part, _ := writer.CreateFormFile("document", filepath.Base(filePath))
	io.Copy(part, file)
	writer.Close()

	url := fmt.Sprintf("https://api.telegram.org/bot%s/sendDocument", TelegramBotToken)
	req, _ := http.NewRequest("POST", url, &buf)
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("telegram error: %s", body)
	}
	return nil
}

/* ================= RETRY ================= */

func retry(fn func() error) error {
	for i := 1; i <= 3; i++ {
		if err := fn(); err == nil {
			return nil
		}
		time.Sleep(time.Duration(i*10) * time.Second)
	}
	return fmt.Errorf("failed after retries")
}

/* ================= UPLOAD LOG ================= */

func loadUploaded() map[string]bool {
	m := make(map[string]bool)
	f, err := os.Open("uploaded.log")
	if err != nil {
		return m
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		m[sc.Text()] = true
	}
	return m
}

func markUploaded(id string) {
	f, _ := os.OpenFile("uploaded.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	defer f.Close()
	f.WriteString(id + "\n")
}

/* ================= MAIN ================= */

func main() {
	if TelegramBotToken == "" || TelegramChatID == "" {
		panic("TELEGRAM_BOT_TOKEN or TELEGRAM_CHAT_ID not set")
	}

	fmt.Println("🚀 Fetching today’s TL;DV links")

	uploaded := loadUploaded()
	queue := make(chan string)

	go func() {
		for id := range queue {
			original := "downloads/" + id + ".mp4"

			files, err := prepareTelegramFiles(original)
			if err != nil {
				fmt.Println("❌ Prepare failed:", id, err)
				continue
			}

			allUploaded := true

			for i, f := range files {
				caption := fmt.Sprintf(
					"Brototype Review\nMeeting ID: %s (Part %d/%d)",
					id, i+1, len(files),
				)

				if err := retry(func() error {
					return uploadToTelegram(f, caption)
				}); err != nil {
					fmt.Println("❌ Upload failed:", caption)
					allUploaded = false
					break
				}

				time.Sleep(UploadDelay)
			}

			if !allUploaded {
				fmt.Println("⚠️ Upload incomplete, will retry next run:", id)
				continue
			}

			os.Remove(original)
			for _, f := range files {
				os.Remove(f)
			}

			markUploaded(id)
			fmt.Println("✅ Uploaded:", id)
		}
	}()

	sem := make(chan struct{}, MaxAPIWorkers)
	ffmpegSem := make(chan struct{}, MaxFFmpegWorkers)
	var wg sync.WaitGroup

	offset := 0
	stop := false

	for !stop {
		wg.Add(1)
		sem <- struct{}{}
		currentOffset := offset

		go func() {
			defer wg.Done()
			defer func() { <-sem }()

			data, err := fetchPage(currentOffset)
			if err != nil || len(data) == 0 {
				stop = true
				return
			}

			for _, r := range data {
				if r.Record == nil || !isToday(r.ModifiedOn) {
					continue
				}

				match := tldvRegex.FindString(*r.Record)
				id := extractMeetingID(match)
				if id == "" || uploaded[id] {
					continue
				}

				ffmpegSem <- struct{}{}
				go func(mid string) {
					defer func() { <-ffmpegSem }()
					if downloadWithFFmpeg(mid) == nil {
						queue <- mid
					}
				}(id)
			}
		}()

		offset += PageSize
	}

	wg.Wait()
	close(queue)

	fmt.Println("🏁 All done")
}
