package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/youtube/v3"
)

const (
	BaseURL          = "https://api.brototype.com/tool/api/review"
	PageSize         = 50
	MaxAPIWorkers    = 5
	MaxFFmpegWorkers = 2
	MaxUploadsPerRun = 5 // YouTube quota safety
)

/* 🔐 API HEADERS */
var headers = map[string]string{
	"Authorization":   "Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJpZCI6ImIxODcxZDA5LTNmMDYtNDg4Zi04MDY5LTNkZTkxZTU1MmRkMyIsInJvbGUiOiJTdHVkZW50IEV4Y2VsbGVuY2UgRXhlY3V0aXZlIiwibW9iaWxlIjoiKzkxLTk4NDY0MzE5MTMiLCJpYXQiOjE3NjY3MjA3NTEsImV4cCI6MTc2Njc2Mzk1MX0.Z5bE31_-Bbu86xpEbBEAAQhkXtr0LncREAnWvmGal2w",
	"x-transaction-id": "51b38d6d-6426-44bf-9a02-c61ad3aaa0b6",
	"Accept":           "application/json",
	"User-Agent":       "Mozilla/5.0",
}

/* 🧩 STRUCTS */
type ApiResponse struct {
	Data []Review `json:"data"`
}

type Review struct {
	Record     *string `json:"record"`
	ModifiedOn string  `json:"modifiedOn"`
}

/* 🔍 REGEX */
var (
	tldvRegex      = regexp.MustCompile(`https://tldv\.io/app/meetings/[a-zA-Z0-9]+/?`)
	meetingIDRegex = regexp.MustCompile(`meetings/([a-zA-Z0-9]+)`)
)

/* 🗓 TODAY CHECK */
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

/* 🌐 FETCH API PAGE */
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
	err = json.Unmarshal(body, &apiResp)
	return apiResp.Data, err
}

/* 🎯 HELPERS */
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

/* 🎬 FFMPEG DOWNLOAD */
func downloadWithFFmpeg(meetingID string) error {
	os.MkdirAll("downloads", 0755)
	output := fmt.Sprintf("downloads/%s.mp4", meetingID)

	cmd := exec.Command(
		"ffmpeg",
		"-y",
		"-i", playlistURL(meetingID),
		"-c", "copy",
		output,
	)

	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	fmt.Println("⬇️ Downloading:", meetingID)
	return cmd.Run()
}

/* 🔐 YOUTUBE AUTH */
func getYouTubeService() (*youtube.Service, error) {
	ctx := context.Background()

	b, err := os.ReadFile("client_secret.json")
	if err != nil {
		return nil, err
	}

	config, err := google.ConfigFromJSON(b, youtube.YoutubeUploadScope)
	if err != nil {
		return nil, err
	}

	tok, err := tokenFromFile("token.json")
	if err != nil {
		authURL := config.AuthCodeURL("state", oauth2.AccessTypeOffline)
		fmt.Println("Open this URL in browser:\n", authURL)
		fmt.Print("Enter code: ")

		var code string
		fmt.Scan(&code)

		tok, err = config.Exchange(ctx, code)
		if err != nil {
			return nil, err
		}
		saveToken("token.json", tok)
	}

	client := config.Client(ctx, tok)
	return youtube.New(client)
}

func tokenFromFile(file string) (*oauth2.Token, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var tok oauth2.Token
	err = json.NewDecoder(f).Decode(&tok)
	return &tok, err
}

func saveToken(path string, token *oauth2.Token) {
	f, _ := os.Create(path)
	defer f.Close()
	json.NewEncoder(f).Encode(token)
}

/* 📤 UPLOAD TO YOUTUBE */
func uploadToYouTube(service *youtube.Service, filePath, meetingID string) error {
	video := &youtube.Video{
		Snippet: &youtube.VideoSnippet{
			Title:       "Brototype Review - " + meetingID,
			Description: "Auto uploaded review recording\nMeeting ID: " + meetingID,
			CategoryId:  "28",
		},
		Status: &youtube.VideoStatus{
			PrivacyStatus: "unlisted",
		},
	}

	file, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer file.Close()

	_, err = service.Videos.
		Insert([]string{"snippet", "status"}, video).
		Media(file).
		Do()

	return err
}

/* 🔁 RETRY */
func retry(attempts int, fn func() error) error {
	var err error
	for i := 1; i <= attempts; i++ {
		err = fn()
		if err == nil {
			return nil
		}
		fmt.Println("🔁 Retry", i, "failed:", err)
		time.Sleep(time.Duration(i) * time.Second)
	}
	return err
}

/* 🔄 FULL PIPELINE FOR ONE MEETING */
func processMeeting(service *youtube.Service, meetingID string) error {
	file := fmt.Sprintf("downloads/%s.mp4", meetingID)

	if err := downloadWithFFmpeg(meetingID); err != nil {
		return err
	}

	err := retry(3, func() error {
		return uploadToYouTube(service, file, meetingID)
	})
	if err != nil {
		return err
	}

	os.Remove(file)
	fmt.Println("🧹 Deleted:", file)
	return nil
}

/* 🧠 MAIN */
func main() {
	fmt.Println("🚀 Fetching today’s TL;DV links")

	var (
		offset  = 0
		wg      sync.WaitGroup
		mu      sync.Mutex
		records []string
		stop    = false
	)

	sem := make(chan struct{}, MaxAPIWorkers)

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

			found := 0
			for _, r := range data {
				if r.Record == nil || !isToday(r.ModifiedOn) {
					continue
				}
				match := tldvRegex.FindString(*r.Record)
				if match != "" {
					mu.Lock()
					records = append(records, match)
					mu.Unlock()
					found++
				}
			}
			if found == 0 {
				stop = true
			}
		}()

		offset += PageSize
	}

	wg.Wait()

	if len(records) > MaxUploadsPerRun {
		records = records[:MaxUploadsPerRun]
	}

	service, err := getYouTubeService()
	if err != nil {
		panic(err)
	}

	fmt.Println("🎬 Processing uploads")
	ffmpegSem := make(chan struct{}, MaxFFmpegWorkers)
	var dlWG sync.WaitGroup

	for _, link := range records {
		id := extractMeetingID(link)
		if id == "" {
			continue
		}

		ffmpegSem <- struct{}{}
		dlWG.Add(1)

		go func(meetingID string) {
			defer dlWG.Done()
			defer func() { <-ffmpegSem }()

			if err := processMeeting(service, meetingID); err != nil {
				fmt.Println("❌ Failed:", meetingID, err)
			} else {
				fmt.Println("✅ Uploaded:", meetingID)
			}
		}(id)
	}

	dlWG.Wait()
	fmt.Println("🏁 All done")
}
