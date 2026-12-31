fixture-envtest: fixture-inner
	$(GOTEST) -tags envtest -run 'TestEnvtestSelected$$' ./pkg/b/

fixture-inner:
	@$(GOTEST) -tags=integration,extra ./pkg/c/...

not-called:
	$(GOTEST) -tags integration ./pkg/a/
