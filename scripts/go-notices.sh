#!/bin/sh
# Prints the licence texts of Go itself and every module compiled into the
# binary, for the image's third-party notices. Fails if a module has none.
set -eu
line="=============================================================================="
goroot=$(go env GOROOT)
printf '%s\nGo %s (standard library and runtime; BSD-3-Clause)\n%s\n' "$line" "$(go env GOVERSION)" "$line"
cat "$goroot/LICENSE"
echo
go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}@{{.Version}} {{.Dir}}{{end}}{{end}}' ./... |
	sort -u | while read -r mod dir; do
		[ -n "$mod" ] || continue
		files=$(find "$dir" -maxdepth 1 -type f | grep -iE '/(licen[cs]e|notice|copying)[^/]*$' | sort || true)
		if [ -z "$files" ]; then
			echo "no licence text for $mod" >&2
			exit 1
		fi
		printf '%s\n%s\n%s\n' "$line" "$mod" "$line"
		for f in $files; do cat "$f"; echo; done
	done
