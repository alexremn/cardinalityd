# The README demo. Recorded with https://github.com/charmbracelet/vhs in a
# directory holding a linux cardinalityd (make build-linux), metrics.prom
# (go run ./tools/fixturegen) and pr.prom (the same with -mutate):
#   docker run --rm -v "$PWD":/vhs ghcr.io/charmbracelet/vhs demo.tape
Output demo.gif
Set Shell "bash"
Set FontSize 14
Set Width 1800
Set Height 600
Set Theme "GitHub Dark"
Set TypingSpeed 35ms
Set Padding 20
Hide
Type `export PATH=/vhs:$PATH PS1='$ ' && cd /vhs` Enter
Type `cardinalityd analyze --source scrape --target metrics.prom --format json > base.json` Enter
Type `cardinalityd analyze --source scrape --target pr.prom --format json > pr.json && clear` Enter
Sleep 1s
Show
Type "cardinalityd top --source scrape --target metrics.prom --limit 6" Sleep 400ms Enter
Sleep 5s
Type "clear" Enter
Type "cardinalityd budget init --report base.json > cardinality-budget.yaml" Sleep 300ms Enter
Sleep 800ms
Type "cardinalityd check --budget cardinality-budget.yaml --baseline base.json --report pr.json" Sleep 400ms Enter
Sleep 8s
