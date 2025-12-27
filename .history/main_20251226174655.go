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

	TelegramBotToken = "8302605194:AAFvfz_rgg1zXI4bPGY95Ttr4njx6UgXx9o"
	TelegramChatID   = "7148897644"

	UploadDelay       = 30 * time.Second
	MaxTelegramSize   = int64(1900 * 1024 * 1024) // ~1.9GB safe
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
	output := input + ".compressed.mp4"

	fmt.Println("🗜️ Compressing video...")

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
		output,
	)

	if err := cmd.Run(); err != nil {
		return "", err
	}
	return output, nil
}

func ensureTelegramSafeFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}

	if info.Size() <= MaxTelegramSize {
		return path, nil
	}

	fmt.Printf("⚠️ File %.2fGB too large, compressing...\n",
		float64(info.Size())/1024/1024/1024)

	return compressVideo(path)
}

/* ================= TELEGRAM ================= */

func uploadToTelegram(filePath, meetingID string) error {
	file, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer file.Close()

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)

	_ = writer.WriteField("chat_id", TelegramChatID)
	_ = writer.WriteField("caption", "Brototype Review\nMeeting ID: "+meetingID)

	part, _ := writer.CreateFormFile("video", filepath.Base(filePath))
	io.Copy(part, file)
	writer.Close()

	url := fmt.Sprintf("https://api.telegram.org/bot%s/sendVideo", TelegramBotToken)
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
	for i := 1; i <= 5; i++ {
		if err := fn(); err == nil {
			return nil
		} else {
			fmt.Println("🔁 Retry", i, "failed:", err)
			time.Sleep(time.Duration(i*10) * time.Second)
		}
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
	fmt.Println("🚀 Fetching today’s TL;DV links")

	uploaded := loadUploaded()
	queue := make(chan string)

	/* TELEGRAM UPLOADER (SINGLE WORKER) */
	go func() {
		for id := range queue {
			original := "downloads/" + id + ".mp4"

			safeFile, err := ensureTelegramSafeFile(original)
			if err != nil {
				fmt.Println("❌ Compression failed:", id, err)
				continue
			}

			err = retry(func() error {
				return uploadToTelegram(safeFile, id)
			})
			if err != nil {
				fmt.Println("❌ Upload failed:", id)
				continue
			}

			os.Remove(original)
			if safeFile != original {
				os.Remove(safeFile)
			}

			markUploaded(id)
			fmt.Println("✅ Uploaded & cleaned:", id)
			time.Sleep(UploadDelay)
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
					if err := downloadWithFFmpeg(mid); err == nil {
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
