package hands

import "time"

// What one result may put before the model. Every token of it is paid for again with each request
// that follows, so a result is cut early and the whole text kept on disk, where the next call can
// read the part it needs.
const (
	// maxOutputLines and maxOutputBytes bound the text of any result, whichever is met first.
	maxOutputLines = 2000
	maxOutputBytes = 50 << 10
	// headShare is the part of a cut output kept from its beginning, in hundredths: the end, where a
	// build or a test says what went wrong, gets the larger part.
	headShare = 40
	// maxLineChars is where one line is cut: minified code and data in one line tell nothing.
	maxLineChars = 2000

	// readLines is how much of a file Read gives when it is not told.
	readLines = 2000
	// maxReadFile is the largest file looked at whole: to edit it, or to show a notebook.
	maxReadFile = 64 << 20

	// grepResults and globResults are how many lines or files a search answers with.
	grepResults   = 250
	globResults   = 200
	maxGrepLine   = 400
	maxGrepFile   = 16 << 20
	maxClosest    = 12
	maxImageSide  = 1568
	maxImageBytes = 3 << 20

	// commandTime is how long a command is waited for before it goes on in the background, when the
	// call does not say; maxCommandTime is the longest a call may say.
	commandTime    = 2 * time.Minute
	maxCommandTime = 10 * time.Minute
	// checkTime is how long a check may take when the call does not say, maxCheckTime when it does. A
	// check is waited for to its end: one that went on elsewhere would have nothing to show.
	checkTime    = 10 * time.Minute
	maxCheckTime = time.Hour
	// maxWaitTime is the longest a WaitFor may last, in the background.
	maxWaitTime = 24 * time.Hour
	// maxJobWait is the longest one BashOutput waits for a job.
	maxJobWait = 10 * time.Minute
	// maxSpool bounds a command's output on disk. A program that prints without end must not fill it.
	maxSpool = 256 << 20
	// tailLines is how much of a job's end is sent along when it finishes.
	tailLines = 30
	// keepOutputs is how long full outputs stay on disk.
	keepOutputs = 7 * 24 * time.Hour
)
