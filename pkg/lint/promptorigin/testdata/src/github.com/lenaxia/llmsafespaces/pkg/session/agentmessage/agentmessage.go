// Package agentmessage is the analyzer fixture's stub.
package agentmessage

type Envelope struct{ Origin, Component string }

func Stamp(text string, env Envelope) (string, error) { return text, nil }

func SentinelLine(env Envelope) (string, error) { return "", nil }

func Compose(message string, from struct{}) (string, error) { return message, nil }
