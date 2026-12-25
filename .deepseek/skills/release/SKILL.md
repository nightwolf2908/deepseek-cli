---
name: release
description: Steps to prepare a new version of DeepSeek CLI. Use it when asked to release, publish or bump the version.
---
1. Check that the working tree is clean with git status. If it is not, stop and ask.
2. Update the `version` constant in main.go. If no version was given, propose one and ask.
3. Run `go vet ./...` and `go test -race ./...`. Stop if anything fails.
4. Build the Linux binary:
   `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -o dist/deepseek-linux-amd64 .`
5. Run `dist/deepseek-linux-amd64 -version` and check that it prints the new version.
6. Write short release notes from `git log` since the last tag. List what changed for users, not every commit.
7. Show the notes and the commands to commit, tag and publish on GitHub Releases. Do not run them unless the user asks.
