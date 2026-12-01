# The README's demo GIF, recorded with vhs (https://github.com/charmbracelet/vhs)
# against the seeded local services:
#
#   make demo            # = make build seed, then vhs docs/demo.tape
#
# Every connection is on localhost (example.config.yaml); the SQL password
# comes from env:LODE_TEST_PASSWORD, which make exports (the compose test
# password). Nothing else is needed.

Output docs/demo.gif

Require lode

Set Shell "bash"
Set FontSize 14
Set Width 1280
Set Height 720
Set Padding 12
Set Framerate 10
Set TypingSpeed 50ms
Set Theme "Catppuccin Mocha"

Hide
Type "export PS1='$ ' && clear"
Enter
Show

# Picker: every connection with a live status.
Type "lode --config example.config.yaml"
Sleep 300ms
Enter
Sleep 2.5s

# Postgres: Tables tab, preview a table.
Enter
Sleep 1.5s
Down 3
Sleep 1s
Enter
Sleep 2s
Escape
Sleep 500ms

# Query tab: run a query.
Type "2"
Sleep 500ms
Type "select status, count(*), sum(total) from orders group by 1 order by 2 desc;"
Sleep 400ms
Ctrl+R
Sleep 2.5s

# ctrl+o: switch to Redis, keys as a tree.
Ctrl+O
Sleep 600ms
Type "redis-local"
Sleep 400ms
Enter
Sleep 2s
Type "t"
Sleep 1.5s
Down 3
Sleep 1.5s

# Kafka: lode.orders in the Messages tab, the newest 20 per partition,
# then following new ones (no consumer group).
Ctrl+O
Sleep 600ms
Type "kafka"
Sleep 400ms
Enter
Sleep 2s
Type "/orders"
Sleep 500ms
Enter
Sleep 500ms
Enter
Sleep 1.5s
Type "o"
Sleep 800ms
Right
Sleep 500ms
Tab
Type "20"
Sleep 500ms
Enter
Sleep 2s
Down 2
Sleep 2.5s

Type "q"
Sleep 500ms
