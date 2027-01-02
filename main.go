// Command main downloads every PDF linked from a web page into the PDFs folder.
package main // executable program

import ( // standard library only
	"context"       // cancellation and timeouts
	"crypto/sha256" // hashes to separate clashing file names
	"database/sql"  // database access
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
	"strconv"       // reading Retry-After
	"strings"       // string helpers
	"time"          // durations

	_ "modernc.org/sqlite" // SQLite driver written in pure Go
) // end of imports

const ( // fixed settings
	pageAddress      = "https://www.liberatedmanuals.com/all.mpl"                                                                       // page listing the manuals
	outputDirectory  = "PDFs"                                                                                                           // download folder
	databaseFile     = "liberatedmanuals.db"                                                                                            // the only state file: request history
	userAgent        = "Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36" // browser identity
	maximumAttempts  = 3                                                                                                                // tries per request
	maximumRedirects = 10                                                                                                               // redirect hops per try
	requestTimeout   = 60 * time.Minute                                                                                                 // hard limit for one request
	idleTimeout      = 5 * time.Minute                                                                                                  // limit for receiving no data
	connectTimeout   = 15 * time.Second                                                                                                 // limit for connecting
	headerTimeout    = 60 * time.Second                                                                                                 // limit for response headers
	shortWindow      = 2 * time.Minute                                                                                                  // short rate window
	shortLimit       = 6                                                                                                                // requests per short window
	longWindow       = time.Hour                                                                                                        // long rate window
	longLimit        = 50                                                                                                               // requests per long window
	windowMargin     = 5 * time.Second                                                                                                  // safety margin for clock and network jitter
	throttleDelay    = 2 * time.Minute                                                                                                  // wait after being throttled
	hourlyDelay      = 15 * time.Minute                                                                                                 // wait after the hourly limit notice
	forbiddenLimit   = 3                                                                                                                // 403 waits per file, and blocked files in a row
	blockedDelay     = 15 * time.Minute                                                                                                 // long wait when the server keeps refusing
	blockedLimit     = 4                                                                                                                // long waits without a download before stopping
) // end of settings

var linkPattern = regexp.MustCompile(`(?i)href\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`) // every link: double, single or no quotes

var ( // error categories
	errPermanent   = errors.New("permanent failure")                 // not worth retrying
	errThrottled   = errors.New("throttled by the server")           // wait, then try again
	errForbidden   = fmt.Errorf("%w: HTTP status 403", errPermanent) // refused by the server
	errHourlyLimit = fmt.Errorf("%w: hourly limit", errThrottled)    // a longer wait is needed
) // end of errors

type rateLimiter struct { // rolling-window request limiter
	database *sql.DB // stores the start time of each request
} // end of rateLimiter

func openRateLimiter(parent context.Context) (*rateLimiter, error) { // open or create the database
	database, openError := sql.Open("sqlite", databaseFile+"?_pragma=busy_timeout(5000)") // wait if briefly locked
	if openError != nil {                                                                 // driver problem
		return nil, openError // cannot continue
	} // end of check
	database.SetMaxOpenConns(1)                                                                                                               // one connection is enough
	if _, createError := database.ExecContext(parent, `CREATE TABLE IF NOT EXISTS requests (sent_at INTEGER NOT NULL)`); createError != nil { // create the table
		database.Close()        // release the file
		return nil, createError // cannot continue
	} // end of check
	return &rateLimiter{database}, nil // ready
} // end of openRateLimiter

func (limiter *rateLimiter) slotDelay(parent context.Context, limit int, window time.Duration) (time.Duration, error) { // wait needed for one window
	var sentAt int64                                                                                                                                     // time of the request that fills the window
	queryError := limiter.database.QueryRowContext(parent, `SELECT sent_at FROM requests ORDER BY sent_at DESC LIMIT 1 OFFSET ?`, limit-1).Scan(&sentAt) // newest first
	if errors.Is(queryError, sql.ErrNoRows) {                                                                                                            // fewer requests than the limit
		return 0, nil // no wait
	} // end of check
	if queryError != nil { // database problem
		return 0, queryError // report it
	} // end of check
	return time.Until(time.Unix(0, sentAt).Add(window + windowMargin)), nil // time until that request expires
} // end of slotDelay

func (limiter *rateLimiter) wait(parent context.Context) error { // block until a request is allowed
	for { // check again after every pause
		expired := time.Now().Add(-longWindow - windowMargin).UnixNano()                                                                    // cutoff for old rows
		if _, deleteError := limiter.database.ExecContext(parent, `DELETE FROM requests WHERE sent_at <= ?`, expired); deleteError != nil { // keep the table small
			return fmt.Errorf("cleaning request history: %w", deleteError) // never send without the history
		} // end of check
		shortDelay, shortError := limiter.slotDelay(parent, shortLimit, shortWindow) // short window
		longDelay, longError := limiter.slotDelay(parent, longLimit, longWindow)     // long window
		if queryError := errors.Join(shortError, longError); queryError != nil {     // database problem
			return fmt.Errorf("reading request history: %w", queryError) // never send without the history
		} // end of check
		delay := max(shortDelay, longDelay) // the stricter limit wins
		if delay <= 0 {                     // allowed now
			break // leave the loop
		} // end of check
		slog.Info("rate limit, waiting", "delay", delay.Round(time.Second)) // explain
		if waitError := pause(parent, delay); waitError != nil {            // wait
			return waitError // Ctrl+C
		} // end of check
	} // end of loop
	if _, insertError := limiter.database.ExecContext(parent, `INSERT INTO requests (sent_at) VALUES (?)`, time.Now().UnixNano()); insertError != nil { // record this request
		return fmt.Errorf("saving request history: %w", insertError) // never send unrecorded
	} // end of check
	return nil // go ahead
} // end of wait

func noticeError(text string) error { // recognize the site's limit messages
	lower := strings.ToLower(text) // ignore letter case
	switch {                       // which notice is it
	case !strings.Contains(lower, "accesses are throttled") && !strings.Contains(lower, "accesses are limited"): // neither
		return nil // not a notice
	case strings.Contains(lower, "last hour"): // hourly limit
		return errHourlyLimit // long wait
	default: // short limit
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
	content, readError := io.ReadAll(body) // read everything
	if readError != nil {                  // network problem
		return readError // retryable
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
	header := make([]byte, 5)                     // room for the PDF signature
	count, readError := io.ReadFull(body, header) // read the signature
	if string(header[:count]) != "%PDF-" {        // not a PDF
		rest, _ := io.ReadAll(io.LimitReader(body, 4096))                              // read the message
		if limit := noticeError(string(header[:count]) + string(rest)); limit != nil { // limit notice
			return limit // wait and retry
		} // end of check
		if readError != nil { // transfer problem
			return fmt.Errorf("reading header: %w", readError) // retryable
		} // end of check
		return fmt.Errorf("%w: response is not a PDF", errPermanent) // do not retry
	} // end of check

	temporaryFile, createError := os.CreateTemp(outputDirectory, "*.part") // partial files never look complete
	if createError != nil {                                                // disk problem
		return fmt.Errorf("%w: %v", errPermanent, createError) // do not retry
	} // end of check
	defer os.Remove(temporaryFile.Name()) // clean up (harmless after rename)
	defer temporaryFile.Close()           // close on every path

	if _, writeError := temporaryFile.Write(header); writeError != nil { // keep the signature
		return writeError // report failure
	} // end of check
	if _, copyError := io.Copy(temporaryFile, body); copyError != nil { // stream the rest
		return copyError // short or stalled download
	} // end of check
	if syncError := temporaryFile.Sync(); syncError != nil { // force to disk
		return syncError // report failure
	} // end of check
	if closeError := temporaryFile.Close(); closeError != nil { // close before renaming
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

type downloader struct { // shared state
	client  *http.Client // HTTP client
	limiter *rateLimiter // request limiter
} // end of downloader

func (loader *downloader) send(parent context.Context, address string, handler responseHandler) (string, error) { // one HTTP request
	if waitError := loader.limiter.wait(parent); waitError != nil { // respect the limits
		return "", waitError // Ctrl+C
	} // end of check

	requestContext, cancel := context.WithTimeout(parent, requestTimeout) // hard deadline
	defer cancel()                                                        // release resources
	idleTimer := time.AfterFunc(idleTimeout, cancel)                      // stall deadline
	defer idleTimer.Stop()                                                // stop the timer

	request, requestError := http.NewRequestWithContext(requestContext, http.MethodGet, address, nil) // build request
	if requestError != nil {                                                                          // bad URL
		return "", fmt.Errorf("%w: %v", errPermanent, requestError) // do not retry
	} // end of check
	request.Header.Set("User-Agent", userAgent)                   // send the browser identity
	request.Header.Set("Accept", "text/html,application/pdf,*/*") // some servers expect this
	response, responseError := loader.client.Do(request)          // send request
	if responseError != nil {                                     // network failure
		return "", responseError // retryable
	} // end of check
	defer response.Body.Close() // free the connection

	switch code := response.StatusCode; { // classify the status
	case code == http.StatusOK: // success
		return "", handler.handle(idleReader{response.Body, idleTimer}, response.Request.URL) // consume body
	case code >= http.StatusMultipleChoices && code < http.StatusBadRequest: // redirect
		target, locationError := response.Location() // where to go
		if locationError != nil {                    // no destination
			return "", fmt.Errorf("%w: %v", errPermanent, locationError) // do not retry
		} // end of check
		return target.String(), nil // follow it under the limiter
	case code == http.StatusForbidden: // refused
		reason, _ := io.ReadAll(io.LimitReader(response.Body, 1024))           // why, if the server says
		slog.Debug("server refused", "status", code, "reason", string(reason)) // show it
		if limit := noticeError(string(reason)); limit != nil {                // a limit sent as 403
			return "", limit // wait for the limit to pass
		} // end of check
		return "", errForbidden // wait before trying again
	case code == http.StatusTooManyRequests: // rate limit
		if seconds, parseError := strconv.Atoi(response.Header.Get("Retry-After")); parseError == nil && seconds > 0 { // server's own delay
			if waitError := pause(parent, time.Duration(seconds)*time.Second); waitError != nil { // obey it
				return "", waitError // Ctrl+C
			} // end of check
		} // end of check
		return "", errThrottled // wait and retry
	case code == http.StatusRequestTimeout: // temporary refusal
		fallthrough // same treatment as server errors
	case code >= http.StatusInternalServerError: // server error
		return "", fmt.Errorf("temporary HTTP status %d", code) // retryable
	default: // 404 and so on
		return "", fmt.Errorf("%w: HTTP status %d", errPermanent, code) // do not retry
	} // end of switch
} // end of send

func (loader *downloader) fetchOnce(parent context.Context, address string, handler responseHandler) error { // follow redirects
	for range maximumRedirects { // bounded hops
		next, sendError := loader.send(parent, address, handler) // one request
		if sendError != nil || next == "" {                      // finished
			return sendError // result
		} // end of check
		address = next // follow the redirect
	} // end of loop
	return fmt.Errorf("%w: too many redirects", errPermanent) // give up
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

func (loader *downloader) fetchWithRetry(parent context.Context, address string, handler responseHandler) error { // retry wrapper
	attempt := 1        // first try
	forbiddenWaits := 0 // waits caused by 403
retry: // jump target for another try
	slog.Debug("requesting", "url", address, "attempt", attempt)                             // log the try
	fetchError := loader.fetchOnce(parent, address, handler)                                 // perform it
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
	slog.Warn("will retry", "url", address, "error", fetchError)                                    // log the reason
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
		name = strings.ToValidUTF8(name[len(name)-200:], "") // keep the end without broken characters
	} // end of check
	return name // finished name
} // end of makeFileName

func extractJobs(content []byte, baseAddress *url.URL) []downloadJob { // unique jobs from HTML
	seenAddresses := map[string]bool{} // URLs already listed
	seenNames := map[string]bool{}     // names already taken
	jobs := []downloadJob{}            // ordered result
	duplicates := 0                    // removed count

	for _, match := range linkPattern.FindAllSubmatch(content, -1) { // every link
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

func alreadySaved(job downloadJob) bool { // is the file on disk
	information, statError := os.Stat(filepath.Join(outputDirectory, job.fileName)) // look it up
	return statError == nil && information.Size() > 0                               // present and not empty
} // end of alreadySaved

func (loader *downloader) downloadOne(parent context.Context, job downloadJob) downloadStatus { // handle one job
	destination := filepath.Join(outputDirectory, job.fileName) // final path
	if alreadySaved(job) {                                      // exists
		slog.Debug("skipping existing file", "file", destination) // log skip
		return statusSkipped                                      // nothing to do
	} // end of check
	started := time.Now()                                                                                            // for the duration log
	if downloadError := loader.fetchWithRetry(parent, job.address, fileHandler{destination}); downloadError != nil { // download
		slog.Error("download failed", "url", job.address, "error", downloadError) // log failure
		if errors.Is(downloadError, errForbidden) {                               // refused every time
			return statusBlocked // report the block
		} // end of check
		return statusFailed // report failure
	} // end of check
	slog.Info("downloaded", "file", destination, "took", time.Since(started).Round(time.Second)) // log success
	return statusDownloaded                                                                      // report success
} // end of downloadOne

func run() error { // program logic, so deferred calls run before exit
	parent, stop := signal.NotifyContext(context.Background(), os.Interrupt) // cancel on Ctrl+C
	defer stop()                                                             // release the handler
	go func() {                                                              // watch in the background
		<-parent.Done() // first Ctrl+C
		stop()          // a second Ctrl+C now kills the program
	}() // start watching

	transport := http.DefaultTransport.(*http.Transport).Clone()               // copy safe defaults
	transport.DialContext = (&net.Dialer{Timeout: connectTimeout}).DialContext // connect limit
	transport.TLSHandshakeTimeout = connectTimeout                             // TLS limit
	transport.ResponseHeaderTimeout = headerTimeout                            // header limit
	client := &http.Client{                                                    // shared client
		Transport: transport, // configured transport
		CheckRedirect: func(*http.Request, []*http.Request) error { // no automatic redirects
			return http.ErrUseLastResponse // so every hop is counted
		}, // end of redirect rule
	} // end of client

	if directoryError := os.MkdirAll(outputDirectory, 0o755); directoryError != nil { // create folder
		return directoryError // cannot continue
	} // end of check
	leftovers, globError := filepath.Glob(filepath.Join(outputDirectory, "*.part")) // files from interrupted runs
	if globError != nil {                                                           // bad pattern
		return globError // cannot continue
	} // end of check
	for _, leftover := range leftovers { // each partial file
		if removeError := os.Remove(leftover); removeError != nil { // delete it
			slog.Warn("cannot remove partial file", "file", leftover, "error", removeError) // explain
		} // end of check
	} // end of loop

	limiter, databaseError := openRateLimiter(parent) // request history
	if databaseError != nil {                         // database problem
		return fmt.Errorf("opening database: %w", databaseError) // cannot continue
	} // end of check
	defer limiter.database.Close()                                                       // close on exit
	loader := &downloader{client, limiter}                                               // ready to download
	page := &pageHandler{}                                                               // holds the listing
	if pageError := loader.fetchWithRetry(parent, pageAddress, page); pageError != nil { // fetch listing
		return fmt.Errorf("fetching page: %w", pageError) // cannot continue
	} // end of check
	jobs := extractJobs(page.content, page.finalAddress) // build the unique list
	if len(jobs) == 0 {                                  // layout change or block page
		preview := page.content[:min(len(page.content), 500)]                                                                  // start of the response
		slog.Debug("unexpected page", "url", page.finalAddress.String(), "bytes", len(page.content), "start", string(preview)) // show what arrived
		return errors.New("no PDF links found")                                                                                // fail loudly
	} // end of check

	missing := 0               // files still to fetch
	for _, job := range jobs { // check each one
		if !alreadySaved(job) { // not on disk
			missing++ // count it
		} // end of check
	} // end of loop
	estimate := time.Duration(missing) * longWindow / longLimit                                    // pace set by the hourly limit
	slog.Info("starting downloads", "files", len(jobs), "missing", missing, "roughTime", estimate) // overview

	statuses := map[int]downloadStatus{}                                // latest result of each job
	blockedInRow := 0                                                   // refused files without a success
	firstBlocked := 0                                                   // where the refusals began
	longWaits := 0                                                      // long waits without a download
	for index := 0; index < len(jobs) && parent.Err() == nil; index++ { // one file at a time
		status := loader.downloadOne(parent, jobs[index]) // download one
		statuses[index] = status                          // remember the result
		switch status {                                   // watch for a lasting block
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
	failed := totals[statusFailed] + totals[statusBlocked]                                                                                // all failures
	slog.Info("finished", "found", len(jobs), "downloaded", totals[statusDownloaded], "skipped", totals[statusSkipped], "failed", failed) // summary
	if parent.Err() != nil {                                                                                                              // interrupted
		return parent.Err() // report it
	} else if failed > 0 { // partial failure
		return fmt.Errorf("%d downloads failed", failed) // report it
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
