#!/bin/sh
# Rebuilds the Japanese and Korean font subsets in internal/assets/files.
#
# Needs curl, Python 3 with fonttools (pip install fonttools) and Go.
# Source: Noto Sans JP and Noto Sans KR variable fonts from Google Fonts,
# SIL Open Font License 1.1. Run from the repository root.
set -eu

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
out=internal/assets/files

get() {
	curl -fsSL "https://raw.githubusercontent.com/google/fonts/main/ofl/$1" -o "$work/$2"
	echo "$3  $work/$2" | sha256sum -c -
}
get 'notosansjp/NotoSansJP%5Bwght%5D.ttf' jp.ttf c2f3b4d463500a2ddcd3849cded1fceeb9fd6d1c32e6cbecd568453ba50fc68f
get 'notosanskr/NotoSansKR%5Bwght%5D.ttf' kr.ttf 194018e6b2b293a7964f037b25c0249ce1418bc9ab3c971060a03aa57861e252

for f in jp kr; do
	fonttools varLib.instancer -q -o "$work/$f-400.ttf" "$work/$f.ttf" wght=400
	fonttools varLib.instancer -q -o "$work/$f-700.ttf" "$work/$f.ttf" wght=700
done

# Regular: JIS X 0208 and KS X 1001 Hangul, so names customers type will print.
pyftsubset "$work/jp-400.ttf" --unicodes-file=tools/fonts/ja-regular.unicodes --no-hinting --output-file="$out/NotoSansJP-Regular.ttf"
pyftsubset "$work/kr-400.ttf" --unicodes-file=tools/fonts/ko-regular.unicodes --no-hinting --output-file="$out/NotoSansKR-Regular.ttf"

# Bold: only what Discover itself prints in headings.
basic=U+0020-007E,U+3000-303F,U+FF01-FF5E
go run ./tools/fontchars ja >"$work/ja.txt"
go run ./tools/fontchars ko >"$work/ko.txt"
pyftsubset "$work/jp-700.ttf" --text-file="$work/ja.txt" --unicodes="$basic" --no-hinting --output-file="$out/NotoSansJP-Bold.ttf"
pyftsubset "$work/kr-700.ttf" --text-file="$work/ko.txt" --unicodes="$basic" --no-hinting --output-file="$out/NotoSansKR-Bold.ttf"
ls -l "$out"/NotoSans*
