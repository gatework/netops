# Shared gates come from the published go-standards; see standard.mk.
include standard.mk

CHECK_EXTRA := modverify set-stdlib

.PHONY: modverify fuzz fuzz-core fuzz-set set-stdlib
modverify:
	$(GO) mod verify

FUZZTIME ?= 30s

# Both library and test imports in this subtree must stay self-contained.
set-stdlib:
	@deps=$$($(GO) list -deps -test -f '{{if not .Standard}}{{or .ForTest .ImportPath}}{{end}}' ./set/...) || exit 1; \
	if echo "$$deps" | grep -Ev '^github.com/gatework/netops/v2/set(/|[.]test$$|$$)'; then echo "unexpected set dependency"; exit 1; fi

fuzz-set:
	$(GO) test -run '^$$' -fuzz '^FuzzSet$$' -fuzztime $(FUZZTIME) ./set
	$(GO) test -run '^$$' -fuzz '^FuzzParse$$' -fuzztime $(FUZZTIME) ./set
	$(GO) test -run '^$$' -fuzz '^FuzzSet$$' -fuzztime $(FUZZTIME) ./set/ipset
	$(GO) test -run '^$$' -fuzz '^FuzzParse$$' -fuzztime $(FUZZTIME) ./set/ipset

fuzz: fuzz-set fuzz-core

fuzz-core:
	$(GO) test -run '^$$' -fuzz FuzzNew -fuzztime $(FUZZTIME) ./parse
	$(GO) test -run '^$$' -fuzz FuzzParse -fuzztime $(FUZZTIME) ./config
	$(GO) test -run '^$$' -fuzz FuzzLines -fuzztime $(FUZZTIME) ./diff
	$(GO) test -run '^$$' -fuzz FuzzParseSelector -fuzztime $(FUZZTIME) ./device
	$(GO) test -run '^$$' -fuzz FuzzDecode -fuzztime $(FUZZTIME) ./change
	$(GO) test -run '^$$' -fuzz FuzzDecodePolicy -fuzztime $(FUZZTIME) ./assess
	$(GO) test -run '^$$' -fuzz FuzzScheduleProgress -fuzztime $(FUZZTIME) ./job

.PHONY: check-consumers
check-consumers:
	./scripts/check-consumers.sh
