// Package httpx implements HTTP authentication, bounded JSON decoding, safe error
// responses and transport deadlines. Middleware must preserve ResponseController
// capabilities through Unwrap; upload admission fails closed without deadlines.
//
// ServeDownload uses a seekable reader for net/http HEAD/Range semantics. It never
// closes the reader: the handler retains ownership until ServeDownload returns.
// Its deadlines cover final buffered output too. They cannot interrupt arbitrary
// reader code or a blocked filesystem syscall. Errors after headers cannot become
// a second JSON response; API errors before headers expose only safe messages.
package httpx
