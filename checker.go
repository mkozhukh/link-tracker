package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/schollz/progressbar/v3"
	"golang.org/x/term"
)

type LinkType int

const (
	Internal LinkType = iota
	External
)

type Link struct {
	URL      string
	Type     LinkType
	FoundOn  string
	IsAnchor bool
}

type PageInfo struct {
	URL     string
	Anchors map[string]bool
	Links   []string
}

type LinkChecker struct {
	startURL    string
	baseURL     *url.URL
	basePath    string
	workers     int
	verbose     bool
	noExternal  bool
	doubleCheck bool
	markdown    bool
	noProgress  bool
	maxLinks    int
	exclude     []string
	binaryCheck string

	queued      map[string]bool // Track links already added to channel
	pageCache   map[string]*PageInfo
	brokenLinks []BrokenLink
	warnings    []Warning
	linkCount   int32 // Use atomic counter

	mu          sync.Mutex
	linkChan    chan Link
	client      *http.Client
	progressBar *progressbar.ProgressBar
}

type BrokenLink struct {
	From  string
	To    string
	Error string
}

type Warning struct {
	From    string
	To      string
	Message string
}

func NewLinkChecker(startURL string, workers int, verbose bool, noExternal bool, timeout int, maxLinks int, exclude []string, binaryCheck string, doubleCheck bool, markdown bool, noProgress bool) *LinkChecker {
	if !strings.HasPrefix(startURL, "http://") && !strings.HasPrefix(startURL, "https://") {
		startURL = "https://" + startURL
	}

	u, _ := url.Parse(startURL)

	basePath := u.Path
	if basePath == "" || basePath == "/" {
		basePath = "/"
	} else if !strings.HasSuffix(basePath, "/") {
		basePath = basePath + "/"
	}

	return &LinkChecker{
		startURL:    startURL,
		baseURL:     u,
		basePath:    basePath,
		workers:     workers,
		verbose:     verbose,
		noExternal:  noExternal,
		maxLinks:    maxLinks,
		exclude:     exclude,
		binaryCheck: binaryCheck,
		doubleCheck: doubleCheck,
		markdown:    markdown,
		noProgress:  noProgress,
		queued:      make(map[string]bool),
		pageCache:   make(map[string]*PageInfo),
		brokenLinks: []BrokenLink{},
		warnings:    []Warning{},
		linkChan:    make(chan Link, maxLinks*10), // Buffer size is 10x maxLinks to prevent deadlocks
		client: &http.Client{
			Timeout: time.Duration(timeout) * time.Second,
		},
	}
}

func (lc *LinkChecker) Run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	// Initialize progress bar if appropriate
	// Show progress if: not verbose mode AND not --no-progress AND output is to terminal
	isTerminal := term.IsTerminal(int(os.Stdout.Fd()))
	if !lc.verbose && !lc.noProgress && isTerminal {
		lc.progressBar = progressbar.NewOptions(
			10,
			progressbar.OptionEnableColorCodes(true),
			progressbar.OptionShowCount(),
			progressbar.OptionSetWidth(40),
			progressbar.OptionSetDescription("Checking links..."),
			progressbar.OptionSetTheme(progressbar.Theme{
				Saucer:        "=",
				SaucerHead:    ">",
				SaucerPadding: " ",
				BarStart:      "[",
				BarEnd:        "]",
			}),
			progressbar.OptionClearOnFinish(),
		)
	}

	var wg sync.WaitGroup

	// Start workers
	for i := 0; i < lc.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lc.worker(ctx)
		}()
	}

	// Add initial link
	lc.linkChan <- Link{
		URL:     lc.startURL,
		Type:    Internal,
		FoundOn: "",
	}

	// Monitor for completion
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()

		noProgressCount := 0
		lastCount := int32(0)

		for {
			select {
			case <-ticker.C:
				currentCount := atomic.LoadInt32(&lc.linkCount)

				// Check if we have pending work
				if len(lc.linkChan) == 0 {
					if currentCount == lastCount {
						noProgressCount++
						if noProgressCount > 20 { // 2 seconds of no progress
							close(lc.linkChan)
							return
						}
					} else {
						noProgressCount = 0
						lastCount = currentCount
					}
				} else {
					noProgressCount = 0
					lastCount = currentCount
				}

				// Also stop if we hit the limit
				if currentCount >= int32(lc.maxLinks) {
					close(lc.linkChan)
					return
				}
			case <-ctx.Done():
				close(lc.linkChan)
				return
			}
		}
	}()

	// Wait for workers to finish
	wg.Wait()

	// Clear progress bar if it exists
	if lc.progressBar != nil {
		lc.progressBar.Finish()
		lc.progressBar.Clear()
	}

	lc.printResults()

	return nil
}

func (lc *LinkChecker) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case link, ok := <-lc.linkChan:
			if !ok {
				return
			}
			lc.processLink(ctx, link)
		}
	}
}

func (lc *LinkChecker) processLink(ctx context.Context, link Link) {
	// Check if already visited
	if atomic.LoadInt32(&lc.linkCount) >= int32(lc.maxLinks) {
		return
	}
	atomic.AddInt32(&lc.linkCount, 1)

	if lc.verbose {
		count := atomic.LoadInt32(&lc.linkCount)
		fmt.Printf("[%d/%d] Checking: %s\n", count, lc.maxLinks, link.URL)
	}

	// Update progress bar if it exists
	if lc.progressBar != nil {
		processed := atomic.LoadInt32(&lc.linkCount)
		queued := len(lc.linkChan)
		total := int(processed) + queued

		// Update max if we discovered more links
		if total > lc.progressBar.GetMax() {
			lc.progressBar.ChangeMax(total)
		}

		// Update current progress
		lc.progressBar.Set(int(processed))

		// Update description with queue info
		desc := fmt.Sprintf("Checking links (%d in queue)", queued)
		lc.progressBar.Describe(desc)
	}

	if link.IsAnchor {
		lc.checkAnchor(link)
		return
	}

	if link.Type == External {
		if !lc.noExternal {
			lc.checkExternalLink(ctx, link)
		}
	} else {
		lc.checkInternalLink(ctx, link)
	}
}

func (lc *LinkChecker) checkExternalLink(ctx context.Context, link Link) {
	// Try HEAD request first
	req, err := http.NewRequestWithContext(ctx, "HEAD", link.URL, nil)
	if err != nil {
		lc.addBrokenLink(link.FoundOn, link.URL, err.Error())
		return
	}

	// Add browser headers to avoid 403 errors
	lc.addBrowserHeaders(req, link.FoundOn)

	resp, err := lc.client.Do(req)
	if err != nil {
		// If HEAD fails with timeout or connection error, try GET with Range header
		if strings.Contains(err.Error(), "timeout") || strings.Contains(err.Error(), "connection") {
			resp, err = lc.tryGetWithRange(ctx, link)
			if err != nil {
				lc.addBrokenLink(link.FoundOn, link.URL, err.Error())
				return
			}
		} else {
			lc.addBrokenLink(link.FoundOn, link.URL, err.Error())
			return
		}
	}
	defer resp.Body.Close()

	// If HEAD returns 403 (Forbidden) or 405 (Method Not Allowed), try GET with Range
	if resp.StatusCode == 403 || resp.StatusCode == 405 || (resp.StatusCode >= 400 && resp.StatusCode < 500 && lc.doubleCheck) {
		resp.Body.Close() // Close the HEAD response body

		resp, err = lc.tryGetWithRange(ctx, link)
		if err != nil {
			lc.addBrokenLink(link.FoundOn, link.URL, err.Error())
			return
		}
		defer resp.Body.Close()
	}

	// Check final status code
	// Accept 206 Partial Content as success (from Range request)
	if resp.StatusCode >= 400 && resp.StatusCode != 206 {
		lc.addBrokenLink(link.FoundOn, link.URL, fmt.Sprintf("HTTP %d", resp.StatusCode))
	}
}

// tryGetWithRange attempts a GET request with Range header to minimize data transfer
func (lc *LinkChecker) tryGetWithRange(ctx context.Context, link Link) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", link.URL, nil)
	if err != nil {
		return nil, err
	}

	// Add browser headers
	lc.addBrowserHeaders(req, link.FoundOn)
	// Request only first 1KB to minimize data transfer
	req.Header.Set("Range", "bytes=0-1023")

	return lc.client.Do(req)
}

func (lc *LinkChecker) checkInternalLink(ctx context.Context, link Link) {
	// Try HEAD request first to check content type
	req, err := http.NewRequestWithContext(ctx, "HEAD", link.URL, nil)
	if err != nil {
		lc.addBrokenLink(link.FoundOn, link.URL, err.Error())
		return
	}

	// Add browser headers
	lc.addBrowserHeaders(req, link.FoundOn)

	resp, err := lc.client.Do(req)
	if err != nil {
		// If HEAD fails, check if it's likely a binary file
		if strings.Contains(err.Error(), "timeout") || strings.Contains(err.Error(), "connection") {
			// Check if URL looks like a binary file
			if lc.isBinaryFile(link.URL) {
				if lc.binaryCheck == "error" {
					lc.addBrokenLink(link.FoundOn, link.URL, "HEAD failed for binary file")
				}
				// Skip binary files when HEAD fails
				return
			}
			// For non-binary files, try to fetch HTML
			lc.fetchAndParseHTML(ctx, link)
			return
		}
		lc.addBrokenLink(link.FoundOn, link.URL, err.Error())
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 && resp.StatusCode != 405 {
		lc.addBrokenLink(link.FoundOn, link.URL, fmt.Sprintf("HTTP %d", resp.StatusCode))
		return
	}

	contentType := resp.Header.Get("Content-Type")
	// If HEAD succeeded and it's HTML, or if HEAD returned 405 (Method Not Allowed), fetch the page
	if strings.Contains(contentType, "text/html") || resp.StatusCode == 405 {
		lc.fetchAndParseHTML(ctx, link)
	}
}

func (lc *LinkChecker) fetchAndParseHTML(ctx context.Context, link Link) {
	req, err := http.NewRequestWithContext(ctx, "GET", link.URL, nil)
	if err != nil {
		return
	}

	// Add browser headers
	lc.addBrowserHeaders(req, link.FoundOn)

	resp, err := lc.client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()

	// Check Content-Length header if available
	const maxSize = 1024 * 1024 // 1MB
	if contentLength := resp.Header.Get("Content-Length"); contentLength != "" {
		if size, err := strconv.ParseInt(contentLength, 10, 64); err == nil && size > maxSize {
			lc.addWarning(link.FoundOn, link.URL, fmt.Sprintf("Page too large: %d bytes (max 1MB)", size))
			return
		}
	}

	// Use LimitReader to prevent reading more than 1MB
	limitedReader := io.LimitReader(resp.Body, maxSize+1)
	body, err := io.ReadAll(limitedReader)
	if err != nil {
		return
	}

	// Check if we hit the limit
	if len(body) > maxSize {
		lc.addWarning(link.FoundOn, link.URL, "Page too large: exceeded 1MB limit")
		return
	}

	pageInfo := &PageInfo{
		URL:     link.URL,
		Anchors: make(map[string]bool),
		Links:   []string{},
	}

	anchors := lc.extractAnchors(string(body))
	for _, anchor := range anchors {
		pageInfo.Anchors[anchor] = true
	}

	links := lc.extractLinks(string(body))
	for _, extractedLink := range links {
		absoluteURL := lc.resolveURL(link.URL, extractedLink)
		if absoluteURL == "" {
			continue
		}

		// Check if link should be excluded
		if lc.shouldExclude(absoluteURL) {
			continue
		}

		pageInfo.Links = append(pageInfo.Links, absoluteURL)

		linkType := lc.getLinkType(absoluteURL)

		// Skip external links if --no-external flag is set
		if lc.noExternal && linkType == External {
			continue
		}

		// Skip if we've hit the limit
		if atomic.LoadInt32(&lc.linkCount) >= int32(lc.maxLinks) {
			break
		}

		if strings.Contains(absoluteURL, "#") {
			parts := strings.Split(absoluteURL, "#")
			baseURL := parts[0]
			anchor := parts[1]

			if baseURL == "" || baseURL == link.URL {
				continue
			}

			lc.sendLink(baseURL, linkType, link.URL, false)
			if linkType == Internal && anchor != "" {
				lc.sendLink(absoluteURL, Internal, link.URL, true)
			}
		} else {
			lc.sendLink(absoluteURL, linkType, link.URL, false)
		}
	}

	lc.mu.Lock()
	lc.pageCache[link.URL] = pageInfo
	lc.mu.Unlock()
}

func (lc *LinkChecker) sendLink(absoluteURL string, linkType LinkType, foundOn string, isAnchor bool) {
	// Check if already visited or queued to avoid duplicates
	lc.mu.Lock()
	if lc.queued[absoluteURL] {
		lc.mu.Unlock()
		return
	}
	// Mark as queued before releasing lock
	lc.queued[absoluteURL] = true
	lc.mu.Unlock()

	// Non-blocking send
	select {
	case lc.linkChan <- Link{
		URL:      absoluteURL,
		Type:     linkType,
		FoundOn:  foundOn,
		IsAnchor: isAnchor,
	}:
		if !isAnchor {
			// Update progress bar max if we added a link
			if lc.progressBar != nil {
				processed := atomic.LoadInt32(&lc.linkCount)
				queued := len(lc.linkChan)
				total := int(processed) + queued
				if total > lc.progressBar.GetMax() {
					lc.progressBar.ChangeMax(total)
				}
			}
		}
	default:
		// Channel full, remove from queued since we're not actually processing it
		fmt.Println("Channel full, restart  from queued:", absoluteURL)
		lc.mu.Lock()
		delete(lc.queued, absoluteURL)
		lc.mu.Unlock()
	}
}

func (lc *LinkChecker) extractLinks(html string) []string {
	var links []string

	hrefRegex := regexp.MustCompile(`(?i)href\s*=\s*["']([^"']+)["']`)
	srcRegex := regexp.MustCompile(`(?i)src\s*=\s*["']([^"']+)["']`)

	for _, match := range hrefRegex.FindAllStringSubmatch(html, -1) {
		if len(match) > 1 {
			link := match[1]
			// Skip template literals and invalid URLs
			if !strings.Contains(link, "${") && !strings.Contains(link, "{{") && !strings.Contains(link, "<%") {
				links = append(links, link)
			}
		}
	}

	for _, match := range srcRegex.FindAllStringSubmatch(html, -1) {
		if len(match) > 1 {
			link := match[1]
			// Skip template literals and invalid URLs
			if !strings.Contains(link, "${") && !strings.Contains(link, "{{") && !strings.Contains(link, "<%") {
				links = append(links, link)
			}
		}
	}

	return links
}

func (lc *LinkChecker) extractAnchors(html string) []string {
	var anchors []string

	idRegex := regexp.MustCompile(`(?i)id\s*=\s*["']([^"']+)["']`)
	nameRegex := regexp.MustCompile(`(?i)<a[^>]+name\s*=\s*["']([^"']+)["']`)

	for _, match := range idRegex.FindAllStringSubmatch(html, -1) {
		if len(match) > 1 {
			anchors = append(anchors, match[1])
		}
	}

	for _, match := range nameRegex.FindAllStringSubmatch(html, -1) {
		if len(match) > 1 {
			anchors = append(anchors, match[1])
		}
	}

	return anchors
}

func (lc *LinkChecker) resolveURL(baseURL, link string) string {
	// Skip non-HTTP schemes and template literals
	if strings.HasPrefix(link, "mailto:") ||
		strings.HasPrefix(link, "tel:") ||
		strings.HasPrefix(link, "javascript:") ||
		strings.HasPrefix(link, "data:") ||
		strings.HasPrefix(link, "blob:") ||
		strings.Contains(link, "${") ||
		strings.Contains(link, "{{") ||
		strings.Contains(link, "<%") {
		return ""
	}

	// Trim whitespace
	link = strings.TrimSpace(link)
	if link == "" || link == "#" {
		return ""
	}

	base, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}

	ref, err := url.Parse(link)
	if err != nil {
		return ""
	}

	resolved := base.ResolveReference(ref)

	// Final validation - ensure it's a valid HTTP(S) URL
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return ""
	}

	return resolved.String()
}

func (lc *LinkChecker) getLinkType(absoluteURL string) LinkType {
	u, err := url.Parse(absoluteURL)
	if err != nil {
		return External
	}

	if u.Host != lc.baseURL.Host {
		return External
	}

	if lc.basePath == "/" {
		return Internal
	}

	path := u.Path
	if !strings.HasSuffix(path, "/") {
		path = path + "/"
	}

	if !strings.HasPrefix(path, lc.basePath) {
		return External
	}

	return Internal
}

func (lc *LinkChecker) checkAnchor(link Link) {
	parts := strings.Split(link.URL, "#")
	if len(parts) != 2 {
		return
	}

	baseURL := parts[0]
	anchor := parts[1]

	lc.mu.Lock()
	pageInfo, exists := lc.pageCache[baseURL]
	lc.mu.Unlock()

	if !exists {
		return
	}

	if !pageInfo.Anchors[anchor] {
		lc.addWarning(link.FoundOn, link.URL, fmt.Sprintf("Anchor '#%s' not found on page", anchor))
	}
}

func (lc *LinkChecker) addBrokenLink(from, to, error string) {
	lc.mu.Lock()
	defer lc.mu.Unlock()

	lc.brokenLinks = append(lc.brokenLinks, BrokenLink{
		From:  from,
		To:    to,
		Error: error,
	})
}

func (lc *LinkChecker) addWarning(from, to, message string) {
	lc.mu.Lock()
	defer lc.mu.Unlock()

	lc.warnings = append(lc.warnings, Warning{
		From:    from,
		To:      to,
		Message: message,
	})
}

// addBrowserHeaders adds User-Agent and Referer headers to make requests appear more like a browser
func (lc *LinkChecker) addBrowserHeaders(req *http.Request, referer string) {
	// Add browser-like User-Agent to avoid bot detection
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36")

	// Add Referer header if we have a valid source page
	if referer != "" {
		req.Header.Set("Referer", referer)
	}

	// Add common browser headers
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/webp,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.5")
}

func (lc *LinkChecker) isBinaryFile(urlStr string) bool {
	// Common binary file extensions
	binaryExtensions := []string{
		// Images
		".jpg", ".jpeg", ".png", ".gif", ".bmp", ".svg", ".ico", ".webp", ".tiff", ".tif",
		// Archives
		".zip", ".tar", ".gz", ".bz2", ".rar", ".7z", ".xz",
		// Documents
		".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".odt", ".ods", ".odp",
		// Media
		".mp3", ".mp4", ".avi", ".mov", ".wmv", ".flv", ".webm", ".wav", ".ogg", ".m4a", ".m4v",
		// Executables and binaries
		".exe", ".dll", ".so", ".dylib", ".app", ".deb", ".rpm", ".dmg", ".pkg", ".msi",
		// Fonts
		".ttf", ".otf", ".woff", ".woff2", ".eot",
		// Data files
		".db", ".sqlite", ".bin", ".dat",
	}

	// Parse URL to get the path
	u, err := url.Parse(urlStr)
	if err != nil {
		return false
	}

	path := strings.ToLower(u.Path)

	// Check if URL ends with any binary extension
	for _, ext := range binaryExtensions {
		if strings.HasSuffix(path, ext) {
			return true
		}
	}

	// Also check if there's a query parameter but the path still has the extension
	// e.g., /file.pdf?version=2
	if u.RawQuery != "" {
		pathWithoutQuery := strings.Split(path, "?")[0]
		for _, ext := range binaryExtensions {
			if strings.HasSuffix(pathWithoutQuery, ext) {
				return true
			}
		}
	}

	return false
}

func (lc *LinkChecker) shouldExclude(link string) bool {
	for _, prefix := range lc.exclude {
		if strings.HasPrefix(link, prefix) {
			return true
		}
	}
	return false
}

func (lc *LinkChecker) printResults() {
	if lc.markdown {
		lc.printMarkdownResults()
	} else {
		lc.printTextResults()
	}
}

func (lc *LinkChecker) printTextResults() {
	fmt.Printf("\n=== Link Check Results ===\n")
	fmt.Printf("Checked %d links\n\n", atomic.LoadInt32(&lc.linkCount))

	if len(lc.brokenLinks) > 0 {
		fmt.Println("❌ Broken Links:")
		for _, broken := range lc.brokenLinks {
			fmt.Printf("  ERROR: %s -> %s (%s)\n", broken.From, broken.To, broken.Error)
		}
		fmt.Println()
	}

	if len(lc.warnings) > 0 {
		fmt.Println("⚠️  Warnings:")
		for _, warning := range lc.warnings {
			fmt.Printf("  WARNING: %s -> %s (%s)\n", warning.From, warning.To, warning.Message)
		}
		fmt.Println()
	}

	if len(lc.brokenLinks) == 0 && len(lc.warnings) == 0 {
		fmt.Println("✅ All links are valid!")
	}
}

func (lc *LinkChecker) printMarkdownResults() {
	fmt.Printf("# Link Check Results\n\n")
	fmt.Printf("**Checked %d links**\n\n", atomic.LoadInt32(&lc.linkCount))

	if len(lc.brokenLinks) > 0 {
		fmt.Println("## ❌ Broken Links\n")
		for _, broken := range lc.brokenLinks {
			// Create markdown link for the source page
			sourceLink := broken.From
			if sourceLink == "" {
				sourceLink = "(root)"
			} else {
				sourceLink = fmt.Sprintf("[%s](%s)", broken.From, broken.From)
			}
			// The broken link itself (not clickable since it's broken)
			fmt.Printf("- **ERROR**: %s → `%s` (%s)\n", sourceLink, broken.To, broken.Error)
		}
		fmt.Println()
	}

	if len(lc.warnings) > 0 {
		fmt.Println("## ⚠️ Warnings\n")
		for _, warning := range lc.warnings {
			// Create markdown link for the source page
			sourceLink := warning.From
			if sourceLink == "" {
				sourceLink = "(root)"
			} else {
				sourceLink = fmt.Sprintf("[%s](%s)", warning.From, warning.From)
			}
			// The target link (might be valid but with issues)
			targetLink := fmt.Sprintf("[%s](%s)", warning.To, warning.To)
			fmt.Printf("- **WARNING**: %s → %s (%s)\n", sourceLink, targetLink, warning.Message)
		}
		fmt.Println()
	}

	if len(lc.brokenLinks) == 0 && len(lc.warnings) == 0 {
		fmt.Println("## ✅ All links are valid!\n")
	}
}
