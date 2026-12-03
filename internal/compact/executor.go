package compact

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// Executor writes page, chapter and overview items with a language model.
// Executors are optional and used only by the CLI (compact --executor); the
// server never calls one. What an executor writes goes through the same
// checks on submit as a page written by a person.
type Executor interface {
	// Name is "<executor>/<model>", for reports and the audit trail.
	Name() string
	WritePage(ctx context.Context, p PagePayload) (Result, error)
	WriteTopic(ctx context.Context, p TopicPayload) (Result, error)
	WriteOverview(ctx context.Context, p OverviewPayload) (Result, error)
}

// isLoopback reports whether the URL names this machine.
func isLoopback(u *url.URL) bool {
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

// pagePrompt is the prompt for a page item. It gives the passages with their
// addresses and the facts that must be covered; the result is validated by
// the same omission check as a human submission.
func pagePrompt(p PagePayload) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Write a concise markdown page titled %q from ONLY the passages below. Cite each passage you use by its address in parentheses, e.g. (memo://chunk/12). Cover every fact listed under FACTS. Do not add anything the passages do not say.\n\nPASSAGES\n", p.Entity.Canonical)
	for _, c := range p.Chunks {
		fmt.Fprintf(&sb, "\n[%s] %s\n%s\n", c.URI, c.Title, c.Text)
	}
	sb.WriteString("\nFACTS\n")
	for _, f := range p.MustCover {
		sb.WriteString("- " + f + "\n")
	}
	if p.Previous != "" {
		sb.WriteString("\nPREVIOUS PAGE (update it)\n" + p.Previous + "\n")
	}
	return sb.String()
}

// topicPrompt is the prompt for a chapter item: the member pages and
// passages, and the examples to quote.
func topicPrompt(p TopicPayload) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Write the markdown chapter titled %q of a book about a knowledge base, from ONLY the material below. %s\n", p.Chapter.Title, topicGuide)
	if p.Chapter.Scope != "" {
		fmt.Fprintf(&sb, "\nSCOPE\n%s\n", p.Chapter.Scope)
	}
	sb.WriteString("\nMEMBERS\n")
	for _, m := range p.Members {
		fmt.Fprintf(&sb, "\n## %s [%s]\n", m.Title, firstOf(m.PageURI, m.URI))
		if m.Page != "" {
			sb.WriteString(m.Page + "\n")
		}
		for _, c := range m.Passages {
			fmt.Fprintf(&sb, "\n[%s] %s\n%s\n", c.URI, c.Title, c.Text)
		}
	}
	if len(p.Examples) > 0 {
		sb.WriteString("\nEXAMPLES (quote word for word)\n")
		for _, c := range p.Examples {
			fmt.Fprintf(&sb, "\n[%s] %s\n%s\n", c.URI, c.Title, c.Text)
		}
	}
	sb.WriteString("\nNAME EVERY ONE OF\n")
	for _, n := range p.MustCover {
		sb.WriteString("- " + n + "\n")
	}
	if p.Previous != "" {
		sb.WriteString("\nPREVIOUS CHAPTER (update it)\n" + p.Previous + "\n")
	}
	return sb.String()
}

// overviewPrompt is the prompt for the overview item, from the chapter pages.
func overviewPrompt(p OverviewPayload) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Write the markdown overview page of a book about the knowledge base %q, from ONLY the chapters below. %s\n\nCHAPTERS\n", p.Namespace, overGuide)
	for _, c := range p.Chapters {
		fmt.Fprintf(&sb, "\n## %s [%s]\n", c.Title, c.PageURI)
		if c.Scope != "" {
			sb.WriteString(c.Scope + "\n")
		}
		if c.Page != "" {
			sb.WriteString(c.Page + "\n")
		}
	}
	if p.Previous != "" {
		sb.WriteString("\nPREVIOUS OVERVIEW (update it)\n" + p.Previous + "\n")
	}
	return sb.String()
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
