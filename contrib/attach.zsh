#compdef attach

_attach_sessions() {
  declare -a sessions
  sessions=( $(attach | sed '1d;s/.*\t[-0-9][0-9]*\t//') )
  _describe -t session 'session' sessions
}

_arguments -s \
  '(-)-v[show version information and exit]' \
  '1:session name:_attach_sessions' \
  '2:command:_path_commands' \
  '*:: :{ shift $((CURRENT-3)) words; _precommand; }'
