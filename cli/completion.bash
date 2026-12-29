# Bash completion for @BINARY@. Source the output of @BINARY@ completion bash.
__start_@FUNCTION@() {
    local value reply directive=0 i word
    local -a args
    COMPREPLY=()
    args=()
    for ((i=1; i<=COMP_CWORD; i++)); do
        word="${COMP_WORDS[i]-}"
        if [[ $word == = && i -lt COMP_CWORD && ${#args[@]} -gt 0 ]]; then
            ((++i))
            args[${#args[@]}-1]="${args[${#args[@]}-1]}=${COMP_WORDS[i]-}"
        else
            args+=("$word")
        fi
    done
    reply=$("${COMP_WORDS[0]}" __completeNoDesc "${args[@]}" 2>/dev/null) || return 0
    while IFS= read -r value; do
        case "$value" in
            :[0-9]*) directive=${value#:} ;;
            '') ;;
            *) COMPREPLY+=("$value") ;;
        esac
    done <<< "$reply"
    if type -t compopt >/dev/null && [[ $directive =~ ^[0-9]+$ ]]; then
        if ((directive & 4)); then compopt +o default 2>/dev/null || :; fi
        if ((directive & 2)); then compopt -o nospace 2>/dev/null || :; fi
    fi
    return 0
}
complete -o default -F __start_@FUNCTION@ @BINARY@
