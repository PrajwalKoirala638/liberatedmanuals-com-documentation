// Command main downloads every PDF linked from a web page into the PDFs folder.
package main // executable program

import ( // standard library only
	"context"       // cancellation and timeouts
	"crypto/sha256" // hashes to separate clashing file names
	"errors"        // error creation and inspection
	"fmt"           // string formatting
	"html"          // decoding HTML entities
	"io"            // stream copying
	"log/slog"      // levelled logging
	"net"           // dial settings
	"net/http"      // HTTP client
	"net/url"       // URL parsing
	"os"            // files and exit codes
	"os/signal"     // Ctrl+C handling
	"path"          // URL path handling
	"path/filepath" // local path handling
	"regexp"        // finding links
	"strings"       // string helpers
	"time"          // durations
) // end of imports

const ( // fixed settings
	pageAddress     = "https://www.liberatedmanuals.com/all.mpl"                                                                       // page listing the manuals
	outputDirectory = "PDFs"                                                                                                           // download folder
	userAgent       = "Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36" // browser identity
	maximumAttempts = 3                                                                                                                // tries per request
	requestTimeout  = 30 * time.Minute                                                                                                 // hard limit for one request
	idleTimeout     = 60 * time.Second                                                                                                 // limit for receiving no data
	connectTimeout  = 15 * time.Second                                                                                                 // limit for connecting
	headerTimeout   = 30 * time.Second                                                                                                 // limit for response headers
	maximumPageSize = 50 << 20                                                                                                         // 50 MiB cap on the listing page
	requestInterval = 73 * time.Second                                                                                                 // under 50 requests per hour
	throttleDelay   = 2 * time.Minute                                                                                                  // wait after being throttled
	hourlyDelay     = 15 * time.Minute                                                                                                 // wait after the hourly limit notice
	forbiddenLimit  = 3                                                                                                                // 403 waits per file, and blocked files in a row
	blockedDelay    = 15 * time.Minute                                                                                                 // long wait when the server keeps refusing
	blockedLimit    = 4                                                                                                                // long waits without a download before stopping
) // end of settings

var linkPattern = regexp.MustCompile(`(?i)href\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`) // every link: double, single or no quotes

var errPermanent = errors.New("permanent failure") // marks errors not worth retrying

var errThrottled = errors.New("throttled by the server") // wait, then try again

var errForbidden = fmt.Errorf("%w: HTTP status 403", errPermanent) // refused by the server

var errHourlyLimit = fmt.Errorf("%w: hourly limit", errThrottled) // a longer wait is needed

var nextRequestTime time.Time // earliest start of the next request

func noticeError(text string) error { // recognize the site's limit messages
	lower := strings.ToLower(text) // ignore letter case
	switch {                       // which notice is it
	case !strings.Contains(lower, "accesses are throttled") && !strings.Contains(lower, "accesses are limited"): // neither
		return nil // not a notice
	case strings.Contains(lower, "last hour"): // hourly limit
		return errHourlyLimit // long wait
	default: // per-minute limit
		return errThrottled // short wait
	} // end of switch
} // end of noticeError

type downloadStatus int // result of one download

const ( // possible results
	statusDownloaded downloadStatus = iota // saved now
	statusSkipped                          // already on disk
	statusFailed                           // could not be saved
	statusBlocked                          // still refused after waiting
) // end of results

type downloadJob struct { // one unit of work
	address  string // URL to fetch
	fileName string // local file name
} // end of downloadJob

type responseHandler interface { // consumes a successful response body
	handle(body io.Reader, finalAddress *url.URL) error // process the stream
} // end of responseHandler

type pageHandler struct { // collects the listing page
	content      []byte   // page bytes
	finalAddress *url.URL // address after redirects
} // end of pageHandler

func (handler *pageHandler) handle(body io.Reader, finalAddress *url.URL) error { // read the page
	content, readError := io.ReadAll(io.LimitReader(body, maximumPageSize+1)) // bounded read
	if readError != nil {                                                     // network problem
		return readError // retryable
	} // end of check
	if len(content) > maximumPageSize { // refuse a truncated list
		return fmt.Errorf("%w: page is too large", errPermanent) // do not retry
	} // end of check
	if notice := noticeError(string(content)); notice != nil { // limit notice
		return notice // wait and retry
	} // end of check
	handler.content, handler.finalAddress = content, finalAddress // keep results
	return nil                                                    // success
} // end of handle

type fileHandler struct { // saves a PDF
	destination string // final file path
} // end of fileHandler

func (handler fileHandler) handle(body io.Reader, _ *url.URL) error { // write the file safely
	temporaryFile, createError := os.CreateTemp(outputDirectory, "*.part") // partial files never look complete
	if createError != nil {                                                // disk problem
		return fmt.Errorf("%w: %v", errPermanent, createError) // do not retry
	} // end of check
	defer os.Remove(temporaryFile.Name()) // clean up (harmless after rename)
	defer temporaryFile.Close()           // close on every path

	header := make([]byte, 5)                                        // room for the PDF signature
	if _, readError := io.ReadFull(body, header); readError != nil { // read the signature
		return fmt.Errorf("reading header: %w", readError) // retryable
	} // end of check
	if string(header) != "%PDF-" { // reject HTML error pages
		notice, _ := io.ReadAll(io.LimitReader(body, 4096))                      // read the message
		if limit := noticeError(string(header) + string(notice)); limit != nil { // limit notice
			return limit // wait and retry
		} // end of check
		return fmt.Errorf("%w: response is not a PDF", errPermanent) // do not retry
	} // end of check
	if _, writeError := temporaryFile.Write(header); writeError != nil { // keep the signature
		return writeError // report failure
	} // end of check
	if _, copyError := io.Copy(temporaryFile, body); copyError != nil { // stream the rest
		return copyError // short or stalled download
	} // end of check
	if closeError := temporaryFile.Close(); closeError != nil { // flush to disk
		return closeError // report failure
	} // end of check
	return os.Rename(temporaryFile.Name(), handler.destination) // publish the complete file
} // end of handle

type idleReader struct { // detects stalled transfers
	source io.Reader   // wrapped stream
	timer  *time.Timer // cancels the request when it fires
} // end of idleReader

func (reader idleReader) Read(buffer []byte) (int, error) { // read and reset the timer
	count, readError := reader.source.Read(buffer) // read from the network
	if count > 0 {                                 // data arrived
		reader.timer.Reset(idleTimeout) // allow more time
	} // end of check
	return count, readError // pass through
} // end of Read

func fetchOnce(parent context.Context, client *http.Client, address string, handler responseHandler) error { // one request
	if waitError := pause(parent, time.Until(nextRequestTime)); waitError != nil { // pace requests
		return waitError // Ctrl+C
	} // end of check
	nextRequestTime = time.Now().Add(requestInterval) // reserve the next slot

	requestContext, cancel := context.WithTimeout(parent, requestTimeout) // hard deadline
	defer cancel()                                                        // release resources
	idleTimer := time.AfterFunc(idleTimeout, cancel)                      // stall deadline
	defer idleTimer.Stop()                                                // stop the timer

	request, requestError := http.NewRequestWithContext(requestContext, http.MethodGet, address, nil) // build request
	if requestError != nil {                                                                          // bad URL
		return fmt.Errorf("%w: %v", errPermanent, requestError) // do not retry
	} // end of check
	request.Header.Set("User-Agent", userAgent)                   // send the browser identity
	request.Header.Set("Accept", "text/html,application/pdf,*/*") // some servers expect this
	response, responseError := client.Do(request)                 // send request
	if responseError != nil {                                     // network failure
		return responseError // retryable
	} // end of check
	defer response.Body.Close() // free the connection

	switch code := response.StatusCode; { // classify the status
	case code == http.StatusOK: // success
		return handler.handle(idleReader{response.Body, idleTimer}, response.Request.URL) // consume body
	case code == http.StatusForbidden: // refused
		reason, _ := io.ReadAll(io.LimitReader(response.Body, 1024))           // why, if the server says
		slog.Debug("server refused", "status", code, "reason", string(reason)) // show it
		if limit := noticeError(string(reason)); limit != nil {                // a limit sent as 403
			return limit // wait for the limit to pass
		} // end of check
		return errForbidden // wait before trying again
	case code == http.StatusTooManyRequests: // rate limit
		return errThrottled // wait and retry
	case code == http.StatusRequestTimeout: // temporary refusal
		fallthrough // same treatment as server errors
	case code >= http.StatusInternalServerError: // server error
		return fmt.Errorf("temporary HTTP status %d", code) // retryable
	default: // 404, 403 and so on
		return fmt.Errorf("%w: HTTP status %d", errPermanent, code) // do not retry
	} // end of switch
} // end of fetchOnce

func pause(parent context.Context, delay time.Duration) error { // wait, unless cancelled
	var cancelled <-chan struct{} = parent.Done() // closed on Ctrl+C
	select {                                      // first event wins
	case <-cancelled: // interrupted
		return parent.Err() // stop now
	case <-time.After(delay): // delay elapsed
		return nil // continue
	} // end of select
} // end of pause

func fetchWithRetry(parent context.Context, client *http.Client, address string, handler responseHandler) error { // retry wrapper
	attempt := 1        // first try
	forbiddenWaits := 0 // waits caused by 403
retry: // jump target for another try
	slog.Debug("requesting", "url", address, "attempt", attempt)                             // log the try
	fetchError := fetchOnce(parent, client, address, handler)                                // perform it
	retryForbidden := errors.Is(fetchError, errForbidden) && forbiddenWaits < forbiddenLimit // 403 worth another try
	if (errors.Is(fetchError, errThrottled) || retryForbidden) && parent.Err() == nil {      // wait and retry
		if retryForbidden { // limited retries
			forbiddenWaits++ // count this wait
		} // end of check
		delay := throttleDelay                     // short wait
		if errors.Is(fetchError, errHourlyLimit) { // hourly notice
			delay = hourlyDelay // long wait
		} // end of check
		slog.Info("server is limiting us, waiting", "delay", delay, "url", address) // explain the pause
		if waitError := pause(parent, delay); waitError != nil {                    // wait it out
			return waitError // Ctrl+C
		} // end of check
		goto retry // does not use up an attempt
	} // end of check
	if fetchError == nil || errors.Is(fetchError, errPermanent) || attempt >= maximumAttempts || parent.Err() != nil { // finished
		return fetchError // success or final error
	} // end of check
	slog.Debug("will retry", "url", address, "error", fetchError)                                   // log the reason
	if waitError := pause(parent, time.Duration(attempt*attempt)*2*time.Second); waitError != nil { // growing delay
		return waitError // Ctrl+C
	} // end of check
	attempt++  // count the try
	goto retry // try again
} // end of fetchWithRetry

func makeFileName(address *url.URL) string { // safe local name from a URL
	name := strings.Map(func(character rune) rune { // filter characters
		if character < 32 || strings.ContainsRune(`<>:"/\|?*`, character) { // illegal on some systems
			return '_' // replace it
		} // end of check
		return character // keep it
	}, path.Base(address.Path)) // last path segment
	if len(name) > 200 { // too long for many file systems
		name = name[len(name)-200:] // keep the end and extension
	} // end of check
	return name // finished name
} // end of makeFileName

func extractJobs(content []byte, baseAddress *url.URL) []downloadJob { // unique jobs from HTML
	seenAddresses := map[string]bool{} // URLs already listed
	seenNames := map[string]bool{}     // names already taken
	jobs := []downloadJob{}            // ordered result
	duplicates := 0                    // removed count

	for _, match := range linkPattern.FindAllSubmatch(content, -1) { // every PDF link
		link := strings.TrimSpace(html.UnescapeString(string(match[1]) + string(match[2]) + string(match[3]))) // only one group is filled
		reference, parseError := url.Parse(link)                                                               // parse the link
		if parseError != nil {                                                                                 // malformed link
			slog.Debug("bad link", "link", link, "error", parseError) // report it
			continue                                                  // next link
		} // end of check
		address := baseAddress.ResolveReference(reference)             // make absolute
		if !strings.HasSuffix(strings.ToLower(address.Path), ".pdf") { // not a PDF
			continue // next link
		} // end of check
		address.Fragment = ""                                                                                                       // fragments do not change the file
		if !strings.EqualFold(strings.TrimPrefix(address.Hostname(), "www."), strings.TrimPrefix(baseAddress.Hostname(), "www.")) { // other site
			slog.Debug("ignoring external link", "url", address.String()) // report it
			continue                                                      // next link
		} // end of check
		address.Scheme, address.Host = baseAddress.Scheme, baseAddress.Host // one spelling per file
		key := address.String()                                             // deduplication key
		if seenAddresses[key] {                                             // duplicate URL
			duplicates++ // count it
			continue     // next link
		} // end of check
		seenAddresses[key] = true             // remember the URL
		name := makeFileName(address)         // choose a file name
		if seenNames[strings.ToLower(name)] { // different URL, same name
			digest := sha256.Sum256([]byte(key))          // hash the URL
			name = fmt.Sprintf("%x-%s", digest[:4], name) // add a short hash
		} // end of check
		seenNames[strings.ToLower(name)] = true     // reserve the name
		jobs = append(jobs, downloadJob{key, name}) // add to the list
	} // end of loop
	slog.Debug("links processed", "unique", len(jobs), "duplicates", duplicates) // summary
	return jobs                                                                  // unique list
} // end of extractJobs

func downloadOne(parent context.Context, client *http.Client, job downloadJob) downloadStatus { // handle one job
	destination := filepath.Join(outputDirectory, job.fileName)                                     // final path
	if information, statError := os.Stat(destination); statError == nil && information.Size() > 0 { // exists
		slog.Debug("skipping existing file", "file", destination) // log skip
		return statusSkipped                                      // nothing to do
	} // end of check
	if downloadError := fetchWithRetry(parent, client, job.address, fileHandler{destination}); downloadError != nil { // download
		slog.Error("download failed", "url", job.address, "error", downloadError) // log failure
		if errors.Is(downloadError, errForbidden) {                               // refused every time
			return statusBlocked // report the block
		} // end of check
		return statusFailed // report failure
	} // end of check
	slog.Info("downloaded", "file", destination) // log success
	return statusDownloaded                      // report success
} // end of downloadOne

func run() error { // program logic, so deferred calls run before exit
	parent, stop := signal.NotifyContext(context.Background(), os.Interrupt) // cancel on Ctrl+C
	defer stop()                                                             // release the handler

	transport := http.DefaultTransport.(*http.Transport).Clone()               // copy safe defaults
	transport.DialContext = (&net.Dialer{Timeout: connectTimeout}).DialContext // connect limit
	transport.TLSHandshakeTimeout = connectTimeout                             // TLS limit
	transport.ResponseHeaderTimeout = headerTimeout                            // header limit
	client := &http.Client{Transport: transport}                               // shared client

	if directoryError := os.MkdirAll(outputDirectory, 0o755); directoryError != nil { // create folder
		return directoryError // cannot continue
	} // end of check
	page := &pageHandler{}                                                                // holds the listing
	if pageError := fetchWithRetry(parent, client, pageAddress, page); pageError != nil { // fetch listing
		return fmt.Errorf("fetching page: %w", pageError) // cannot continue
	} // end of check
	jobs := extractJobs(page.content, page.finalAddress) // build the unique list
	if len(jobs) == 0 {                                  // layout change or block page
		preview := page.content[:min(len(page.content), 500)]                                                                  // start of the response
		slog.Debug("unexpected page", "url", page.finalAddress.String(), "bytes", len(page.content), "start", string(preview)) // show what arrived
		return errors.New("no PDF links found")                                                                                // fail loudly
	} // end of check

	slog.Info("starting downloads", "files", len(jobs), "longestWait", time.Duration(len(jobs))*requestInterval) // time estimate
	statuses := map[int]downloadStatus{}                                                                         // latest result of each job
	blockedInRow := 0                                                                                            // refused files without a success
	firstBlocked := 0                                                                                            // where the refusals began
	longWaits := 0                                                                                               // long waits without a download
	for index := 0; index < len(jobs) && parent.Err() == nil; index++ {                                          // one file at a time
		status := downloadOne(parent, client, jobs[index]) // download one
		statuses[index] = status                           // remember the result
		switch status {                                    // watch for a lasting block
		case statusBlocked: // refused
			if blockedInRow == 0 { // first refusal
				firstBlocked = index // remember the place
			} // end of check
			blockedInRow++ // count it
		case statusDownloaded: // access works
			blockedInRow, longWaits = 0, 0 // start over
		} // end of switch
		if blockedInRow < forbiddenLimit { // not blocked
			continue // next file
		} // end of check
		if longWaits >= blockedLimit { // still refused after every wait
			slog.Error("stopping: the server keeps refusing downloads") // explain
			break                                                       // stop asking
		} // end of check
		longWaits++                                                                        // count this wait
		slog.Info("waiting before trying again", "delay", blockedDelay, "wait", longWaits) // explain the pause
		if pause(parent, blockedDelay) != nil {                                            // Ctrl+C
			break // stop waiting
		} // end of check
		index, blockedInRow = firstBlocked-1, 0 // go back to the refused files
	} // end of loop
	totals := map[downloadStatus]int{} // count by outcome
	for _, status := range statuses {  // read results
		totals[status]++ // tally
	} // end of loop
	slog.Info("finished", "found", len(jobs), "downloaded", totals[statusDownloaded], "skipped", totals[statusSkipped], "failed", totals[statusFailed]+totals[statusBlocked]) // summary
	if parent.Err() != nil {                                                                                                                                                  // interrupted
		return parent.Err() // report it
	} else if totals[statusFailed]+totals[statusBlocked] > 0 { // partial failure
		return fmt.Errorf("%d downloads failed", totals[statusFailed]+totals[statusBlocked]) // report it
	} // end of check
	return nil // full success
} // end of run

func main() { // entry point
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))) // debug to console
	if runError := run(); runError != nil {                                                                 // run the program
		slog.Error("program ended with an error", "error", runError) // explain
		os.Exit(1)                                                   // failure exit code
	} // end of check
} // end of main
