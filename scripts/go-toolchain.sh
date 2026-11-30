#!/bin/sh
# Resolves the exact Go toolchain the checks must use: the toolchain
# directive of go.mod, otherwise its go directive. `make check` and the
# pre-push hook both export this as GOTOOLCHAIN so a head that passes
# locally also passes in CI.
set -eu

if [ -n "${QK_GOTOOLCHAIN:-}" ]; then
	printf '%s\n' "$QK_GOTOOLCHAIN"
	exit 0
fi

gofile=${1:-go.mod}
if [ ! -f "$gofile" ]; then
	exit 0
fi

CR=$(printf '\r')
toolchain=
goversion=
inblock=

while IFS= read -r line || [ -n "$line" ]; do
	case $line in *"$CR") line=${line%"$CR"} ;; esac
	case $line in *"//"*) line=${line%%//*} ;; esac
	set -f
	# shellcheck disable=SC2086 # split the line into words, globbing off
	set -- $line
	set +f
	if [ "$#" -eq 0 ]; then
		continue
	fi
	if [ -n "$inblock" ]; then
		if [ "$1" = ")" ]; then
			inblock=
		fi
		continue
	fi
	# Any directive whose first word is followed by a lone `(` opens a
	# block (require, replace, exclude, retract, godebug, tool, ...):
	# its contents are never a toolchain or go directive.
	if [ "$#" -gt 1 ] && [ "$2" = "(" ]; then
		inblock=1
		continue
	fi
	case $1 in
		toolchain)
			if [ -z "$toolchain" ] && [ "$#" -gt 1 ] && [ "$2" != "default" ]; then
				toolchain=$2
			fi
			;;
		go)
			if [ -z "$goversion" ] && [ "$#" -gt 1 ]; then
				goversion=$2
			fi
			;;
	esac
done < "$gofile"

ver=
if [ -n "$toolchain" ]; then
	ver=$toolchain
elif [ -n "$goversion" ]; then
	ver=go$goversion
else
	exit 0
fi

# A bare "go 1.26" directive means 1.26.0.
v=${ver#go}
major=${v%%.*}
rest=${v#*.}
if [ "$v" != "$major" ] && [ -n "$major" ] && [ "$rest" = "${rest%%[!0-9]*}" ]; then
	v=$major.$rest.0
fi

# is_version accepts goMAJOR.MINOR plus an optional .PATCH, rcN or betaN.
is_version() (
	x=${1#go}
	case $x in
		[0-9]*.[0-9]*) ;;
		*) return 1 ;;
	esac
	case ${x%%.*} in "" | *[!0-9]*) return 1 ;; esac
	r=${x#*.}
	case $r in
		[0-9]*.[0-9]*)
			case ${r%%.*} in "" | *[!0-9]*) return 1 ;; esac
			case ${r#*.} in "" | *[!0-9]*) return 1 ;; esac
			;;
		[0-9]*rc[0-9]*)
			case ${r%%rc*} in "" | *[!0-9]*) return 1 ;; esac
			case ${r#*rc} in "" | *[!0-9]*) return 1 ;; esac
			;;
		[0-9]*beta[0-9]*)
			case ${r%%beta*} in "" | *[!0-9]*) return 1 ;; esac
			case ${r#*beta} in "" | *[!0-9]*) return 1 ;; esac
			;;
		[0-9]*)
			case $r in "" | *[!0-9]*) return 1 ;; esac
			;;
		*) return 1 ;;
	esac
	return 0
)

# A bad directive must never fail a check because of this script.
if is_version "go$v"; then
	printf '%s\n' "go$v"
else
	echo "go-toolchain: unrecognised Go version '$ver' in $gofile" >&2
fi
exit 0
