package web_test

// Shared string constants for the tests of this package. goconst counts the
// literals of the whole package, so a literal that three tests repeat fails
// Hub Go Static Checks. A new test reuses a constant from here, or adds one
// here, and never declares its own copy in a test file.
const (
	chatElsewhere = "elsewhere"
	chatWork      = "work"
	textHello     = "hello"
	textHiThere   = "hi there"
	titleOther    = "Other"
	todoRezero    = "rezero"

	fileToolCard    = "toolcard.js"
	fileAttach      = "attach.js"
	fileNotice      = "notice.js"
	fileChatView    = "chatview.js"
	fileChatSession = "chatsession.js"
	promptSub1      = "sub-1"
	keyDisplayMeta  = "display_metadata"
	keyDisplayKind  = "display_kind"
	keyIsError      = "is_error"
	keyDurationMS   = "duration_ms"
	keyResultSize   = "result_size"
	keyToolOutcome  = "tool_outcome"
	keySubmission   = "submission_id"
	choiceSession   = "session"
	statusError     = "error"
	textOnIt        = "on it"

	keySteer = "steer"
	byUser   = "user"

	nameAlice         = "Alice"
	titleCompanion    = "Companion"
	timeDigest        = "09:30"
	textNope          = "nope"
	schedEvery3h      = "every 3 hours"
	keyArchived       = "archived"
	toolPagePublish   = "page_publish"
	topicWeather      = "weather"
	statusInterrupted = "interrupted"
	keyTaskIndex      = "task_index"
)
