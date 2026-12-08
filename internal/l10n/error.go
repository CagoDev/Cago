package l10n

import (
	"strings"

	"github.com/nicksnyder/go-i18n/v2/i18n"
)

// msgCause joins the message of an error and the message of its cause.
var msgCause = &i18n.Message{
	ID:          "l10n.cause",
	Description: "An error message followed by the error that caused it.",
	Other:       "{{.Message}}: {{.Cause}}",
}

// localizedError is an error whose message can be translated.
type localizedError struct {
	msg   *i18n.Message
	data  Data
	cause error
	// kind is the sentinel error that errors.Is matches; it is not shown.
	kind error
}

// Mark returns an error whose message is m with the template fields in data
// and for which errors.Is(err, kind) reports true. Unlike with Wrap, the
// message of kind is not shown: kind classifies the error, such as
// vm.ErrInvalidSpec, while m says what exactly is wrong.
func Mark(kind error, m *i18n.Message, data Data) error {
	return &localizedError{msg: m, data: data, kind: kind}
}

// Is reports whether target is the kind given to Mark.
func (e *localizedError) Is(target error) bool { return e.kind != nil && target == e.kind }

// NewError returns an error whose message is m with the template fields in
// data. Its Error method renders the message in English; Localizer.Error
// renders it in the Localizer's language.
func NewError(m *i18n.Message, data Data) error {
	return &localizedError{msg: m, data: data}
}

// Wrap is like NewError, but the error is caused by err: its message is
// followed by the message of err, and errors.Is and errors.As look at err.
// If err is nil, Wrap is the same as NewError.
func Wrap(err error, m *i18n.Message, data Data) error {
	return &localizedError{msg: m, data: data, cause: err}
}

func (e *localizedError) Error() string { return New().Error(e) }

func (e *localizedError) Unwrap() error { return e.cause }

// Error renders the message of err in the language of l. It translates
// every error in the chain that was created by NewError, Wrap or Mark, or
// restored by Decode. An error that only adds English text in front of the
// error it wraps, such as one of fmt.Errorf("start: %w", err), keeps that
// text; an error created by errors.Join has each of its errors rendered on
// its own line. Other errors are shown in English, as their Error method
// returns them. Error returns "" for a nil err.
func (l *Localizer) Error(err error) string {
	if err == nil {
		return ""
	}
	switch e := err.(type) {
	case *localizedError:
		s := l.Text(e.msg, e.data)
		if e.cause != nil {
			s = l.Text(msgCause, Data{"Message": s, "Cause": l.Error(e.cause)})
		}
		return s
	case *decodedError:
		return l.decoded(e.enc)
	}
	if errs, ok := joined(err); ok {
		texts := make([]string, len(errs))
		for i, inner := range errs {
			texts[i] = l.Error(inner)
		}
		return strings.Join(texts, "\n")
	}
	if prefix, inner, ok := prefixed(err); ok {
		return prefix + l.Error(inner)
	}
	return err.Error()
}

// joined returns the errors of err if err lists them one per line, as one
// created by errors.Join does.
func joined(err error) ([]error, bool) {
	j, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return nil, false
	}
	errs := j.Unwrap()
	english := make([]string, len(errs))
	for i, inner := range errs {
		english[i] = inner.Error()
	}
	return errs, err.Error() == strings.Join(english, "\n")
}

// prefixed reports whether err wraps inner and only adds the text prefix
// in front of the message of inner, as fmt.Errorf("start: %w", inner) does.
func prefixed(err error) (prefix string, inner error, ok bool) {
	w, isWrapper := err.(interface{ Unwrap() error })
	if !isWrapper {
		return "", nil, false
	}
	if inner = w.Unwrap(); inner == nil {
		return "", nil, false
	}
	prefix, ok = strings.CutSuffix(err.Error(), inner.Error())
	return prefix, inner, ok
}
