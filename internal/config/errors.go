package config

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Problem is a single configuration error.
type Problem struct {
	// Line is the 1-based line in the config file, or 0 when unknown.
	Line int
	// Field is the location in the schema, such as
	// "projects[0].workspaces[1].processes[2].mode". It may be empty.
	Field   string
	Message string
}

func (p Problem) String() string {
	var b strings.Builder
	if p.Line > 0 {
		fmt.Fprintf(&b, "line %d: ", p.Line)
	}
	if p.Field != "" {
		b.WriteString(p.Field)
		b.WriteString(": ")
	}
	b.WriteString(p.Message)
	return b.String()
}

// ValidationError reports every problem found in a configuration file.
type ValidationError struct {
	Source   string
	Problems []Problem
}

func (e *ValidationError) Error() string {
	if len(e.Problems) == 1 {
		return fmt.Sprintf("invalid config %s: %s", e.Source, e.Problems[0])
	}
	var b strings.Builder
	fmt.Fprintf(&b, "invalid config %s: %d problems:", e.Source, len(e.Problems))
	for _, p := range e.Problems {
		b.WriteString("\n  - ")
		b.WriteString(p.String())
	}
	return b.String()
}

// yamlProblems converts YAML syntax and type errors into problems.
func yamlProblems(err error) []Problem {
	var te *yaml.TypeError
	if errors.As(err, &te) {
		problems := make([]Problem, 0, len(te.Errors))
		for _, msg := range te.Errors {
			problems = append(problems, yamlProblem(msg))
		}
		return problems
	}
	return []Problem{yamlProblem(strings.TrimPrefix(err.Error(), "yaml: "))}
}

// unknownFieldMessage matches the YAML library's strict-mode error, which
// names internal Go types that mean nothing to users.
var unknownFieldMessage = regexp.MustCompile(`^field (\S+) not found in type \S+$`)

// yamlProblem extracts the "line N: " prefix used by the YAML library.
func yamlProblem(msg string) Problem {
	p := Problem{Message: msg}
	if rest, ok := strings.CutPrefix(msg, "line "); ok {
		if num, text, ok := strings.Cut(rest, ": "); ok {
			if line, err := strconv.Atoi(num); err == nil {
				p = Problem{Line: line, Message: text}
			}
		}
	}
	if m := unknownFieldMessage.FindStringSubmatch(p.Message); m != nil {
		p.Message = fmt.Sprintf("unknown field %q", m[1])
	}
	return p
}
