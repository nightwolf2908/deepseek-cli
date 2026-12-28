package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

func searchWeb(ctx context.Context, client *http.Client, api *connection, query string) (string, error) {
	const resultCount = 5
	query = strings.TrimSpace(query)
	if query == "" || !utf8.ValidString(query) || utf8.RuneCountInString(query) > 128 {
		return "", errors.New("web search requires a query of 1–128 characters")
	}
	if api.key != "" && strings.Contains(query, api.key) {
		return "", errors.New("the web search query contains a credential")
	}

	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	response, err := api.post(ctx, client, api.base+"/v1/tools/search", map[string]any{
		"query": query,
		"count": resultCount,
	})
	if err != nil {
		return "", fmt.Errorf("web search failed: %w", err)
	}
	defer response.Body.Close()

	var reply struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Summary string `json:"summary"`
			Snippet string `json:"snippet"`
			Date    string `json:"date"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&reply); err != nil {
		return "", fmt.Errorf("could not read web search results: %w", err)
	}
	if reply.Results == nil {
		return "", errors.New("DeepSeek web search returned no results field")
	}

	var results strings.Builder
	seen := make(map[string]bool, resultCount)
	for _, item := range reply.Results {
		link, err := url.Parse(item.URL)
		if err != nil || (link.Scheme != "https" && link.Scheme != "http") ||
			link.Hostname() == "" || link.User != nil || seen[item.URL] {
			continue
		}
		seen[item.URL] = true
		title := strings.TrimSpace(item.Title)
		if title == "" {
			title = link.Hostname()
		}
		summary := strings.TrimSpace(item.Summary)
		if summary == "" {
			summary = strings.TrimSpace(item.Snippet)
		}
		fmt.Fprintf(&results, "%d. %s\nURL: %s\n", len(seen), excerpt(title, 300), item.URL)
		if date, err := time.Parse(time.RFC3339, item.Date); err == nil {
			fmt.Fprintf(&results, "Published: %s\n", date.Format(time.DateOnly))
		}
		if summary != "" {
			fmt.Fprintln(&results, excerpt(summary, 1800))
		}
		fmt.Fprintln(&results)
		if len(seen) == resultCount {
			break
		}
	}
	if results.Len() == 0 {
		return "Web search returned no usable results.", nil
	}
	return results.String(), nil
}

// fetchPage pide a DeepSeek el contenido de una página pública en Markdown.
func fetchPage(ctx context.Context, client *http.Client, api *connection, address string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	response, err := api.post(ctx, client, api.base+"/v1/tools/fetch", map[string]any{"url": address})
	if err != nil {
		return "", fmt.Errorf("could not read the page: %w", err)
	}
	defer response.Body.Close()
	var page struct {
		Title   string `json:"title"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 16<<20)).Decode(&page); err != nil {
		return "", fmt.Errorf("could not read the page: %w", err)
	}
	if strings.TrimSpace(page.Content) == "" {
		return "", errors.New("the page has no readable text")
	}
	return fmt.Sprintf("URL: %s\nTitle: %s\n\n%s", address, page.Title, excerpt(page.Content, 2*maxToolText)), nil
}

// webAddress valida la dirección y devuelve su dominio, que define el permiso.
func webAddress(address string) (string, error) {
	link, err := url.Parse(address)
	if err != nil || link.Scheme != "https" && link.Scheme != "http" || link.Hostname() == "" || link.User != nil || len(address) > 8192 {
		return "", errors.New("provide an http or https address without credentials")
	}
	return strings.ToLower(link.Hostname()), nil
}
