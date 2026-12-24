package actionexecutor

import "github.com/Zampfi/zamp-sdk/go/v2/internal/executor"

// HttpClientError is a failed call: Message is its text, and Kind says what failed (one of the Kind
// constants). errors.Is with ErrValidation and the five after it tells at which stage it failed.
type HttpClientError = executor.HttpClientError

// The stages at which a call fails. Every HttpClientError that the SDK returns matches exactly one of
// them with errors.Is.
var (
	// ErrValidation: invalid input, such as params that are not an object. Nothing was sent.
	ErrValidation = executor.ErrValidation
	// ErrMissingConfig: there is no base URL or no token. Nothing was sent.
	ErrMissingConfig = executor.ErrMissingConfig
	// ErrRequestFailed: the HTTP request failed: a status that is not 2xx (StatusCode has it), a
	// network error, or no answer in the time the SDK gives one request.
	ErrRequestFailed = executor.ErrRequestFailed
	// ErrInvalidResponse: an answer the SDK cannot use: not JSON, larger than 64 MiB, without an id
	// or a status, with a status the SDK does not know, or asking for an approval without naming it.
	ErrInvalidResponse = executor.ErrInvalidResponse
	// ErrActionFailed: the action ran and ended in failure: FAILED, or stopped as CANCELED, TERMINATED
	// or TIMED_OUT. It may have done part of its work.
	ErrActionFailed = executor.ErrActionFailed
	// ErrActionTimeout: the SDK stopped waiting for a durable action that is still running at the
	// platform (ActionId names it).
	ErrActionTimeout = executor.ErrActionTimeout
)

// Kinds of an HttpClientError.
const (
	// KindHttpClientError: the HTTP request failed or could not be made, or its answer cannot be read
	// or reports an error.
	KindHttpClientError = executor.KindHttpClientError
	// KindRuntimeError: the action ended in failure, or with a status the SDK cannot use.
	KindRuntimeError = executor.KindRuntimeError
	// KindTimeoutError: the SDK stopped waiting for a durable action.
	KindTimeoutError = executor.KindTimeoutError
	// KindKeyError: a ZAMP_* variable or a field of the answer is missing. Message is its name, in
	// quotes.
	KindKeyError = executor.KindKeyError
	// KindValueError: invalid input.
	KindValueError = executor.KindValueError
)
