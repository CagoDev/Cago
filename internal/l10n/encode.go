package l10n

import (
	"errors"
	"strings"

	"github.com/nicksnyder/go-i18n/v2/i18n"
)

// Encoded is an error in a form that can be stored or sent, for example as
// JSON, and translated when it is shown, possibly by another process. Encode
// creates it and Decode turns it back into an error.
//
// An Encoded is one of four kinds of node:
//   - a message: ID is set; Data holds its template fields, Text its English
//     rendering, and Cause, if not nil, the error that caused it;
//   - an English prefix: ID is empty and Cause is set; Text is the English
//     text that an error such as fmt.Errorf("start: %w", err) adds in front
//     of Cause;
//   - a list: Join holds the errors of errors.Join;
//   - plain text: Text is the English message of any other error.
//
// Template field values must survive the encoding used, such as strings
// for JSON; numbers come back as float64 from encoding/json.
type Encoded struct {
	ID    string     `json:"id,omitempty"`
	Data  Data       `json:"data,omitempty"`
	Text  string     `json:"text,omitempty"`
	Cause *Encoded   `json:"cause,omitempty"`
	Join  []*Encoded `json:"join,omitempty"`
}

// Encode returns the encoded form of err, or nil for a nil err. The kind
// given to Mark is not kept: errors.Is does not match it after Decode.
func Encode(err error) *Encoded {
	if err == nil {
		return nil
	}
	switch e := err.(type) {
	case *localizedError:
		return &Encoded{ID: e.msg.ID, Data: e.data, Text: New().Text(e.msg, e.data), Cause: Encode(e.cause)}
	case *decodedError:
		return e.enc
	}
	if errs, ok := joined(err); ok {
		enc := &Encoded{Join: make([]*Encoded, len(errs))}
		for i, inner := range errs {
			enc.Join[i] = Encode(inner)
		}
		return enc
	}
	if prefix, inner, ok := prefixed(err); ok {
		return &Encoded{Text: prefix, Cause: Encode(inner)}
	}
	return &Encoded{Text: err.Error()}
}

// Decode returns the error that e encodes, or nil for a nil e. Its Error
// method returns the English text; Localizer.Error translates the messages
// by their ID. A message that the program does not know, for example one
// recorded by another version of Cago, is shown in its recorded English.
func Decode(e *Encoded) error {
	if e == nil {
		return nil
	}
	return &decodedError{enc: e}
}

// Restore returns the error recorded as enc and its English text, the two
// forms in which an error is stored or sent: the error that enc encodes,
// or, if enc is nil or empty, as when it was written by an older version
// of Cago, an error with the message text. It returns nil if neither form
// describes an error.
func Restore(enc *Encoded, text string) error {
	if enc != nil && !enc.empty() {
		return Decode(enc)
	}
	if text != "" {
		return errors.New(text)
	}
	return nil
}

// empty reports whether e describes no error: it has neither a message, a
// text, a cause nor a list.
func (e *Encoded) empty() bool {
	return e.ID == "" && e.Text == "" && e.Cause == nil && len(e.Join) == 0
}

// decodedError is an error restored by Decode.
type decodedError struct {
	enc *Encoded
}

func (e *decodedError) Error() string { return New().Error(e) }

// decoded renders the node e in the language of l.
func (l *Localizer) decoded(e *Encoded) string {
	switch {
	case e.ID != "":
		s := l.byID(e.ID, e.Data, e.Text)
		if e.Cause != nil {
			s = l.Text(msgCause, Data{"Message": s, "Cause": l.decoded(e.Cause)})
		}
		return s
	case e.Cause != nil:
		return e.Text + l.decoded(e.Cause)
	case e.Join != nil:
		texts := make([]string, len(e.Join))
		for i, inner := range e.Join {
			if inner != nil {
				texts[i] = l.decoded(inner)
			}
		}
		return strings.Join(texts, "\n")
	}
	return e.Text
}

// byID renders the message with the given ID, which the program's message
// files must contain, falling back to English and then to fallback.
func (l *Localizer) byID(id string, data Data, fallback string) string {
	lc := &i18n.LocalizeConfig{MessageID: id, TemplateData: data}
	s, err := l.loc.Localize(lc)
	if err == nil || s != "" && errors.As(err, new(*i18n.MessageNotFoundErr)) {
		return s
	}
	if s, err := l.english.Localize(lc); err == nil {
		return s
	}
	return fallback
}
