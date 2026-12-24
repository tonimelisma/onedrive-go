package graph

// MostSpecificErrorCodeForTest returns the innermost Graph error code in a raw
// error response body, falling back to the outer code, sanitized like the code
// on a GraphError. The live preflights read an answer without the client and
// need the view of it the client has: a backend read-only window is an outer
// accessDenied whose inner code is the only thing that identifies it.
func MostSpecificErrorCodeForTest(body []byte) string {
	code, _, innerCodes := parseGraphErrorBody(body)

	return sanitizeGraphErrorText(mostSpecificCode(code, innerCodes))
}
