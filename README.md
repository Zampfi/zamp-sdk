# zamp-sdk

SDKs for executing actions on the [Zamp](https://zamp.ai) platform.

| Folder | What it is |
|---|---|
| [`python/`](python/) | The Python SDK, published to PyPI as [`zamp-sdk`](https://pypi.org/project/zamp-sdk/). Usage and development: [python/README.md](python/README.md). |
| [`go/`](go/) | The Go SDK, module `github.com/Zampfi/zamp-sdk/go/v2`: action calls, datasets, log blocks, questions to a person, checkpoints and the run context. [go/README.md](go/README.md). |
| [`spec/`](spec/) | The wire contract both SDKs speak, written once; each SDK tests its constants against it. |
| [`conformance/`](conformance/) | Cases both SDKs must pass, for the modules both have: stub answers in, requests and results out. |
| [`PARITY.md`](PARITY.md) | What each SDK has: a matrix of every feature against both languages, and under it the public names behind each feature, or which language has it alone and why; checked in CI. |
| [`AGENTS.md`](AGENTS.md) | The rule for agents and people: a module in both languages changes in both, in one pull request. `CLAUDE.md` is one line that points to it. |

Releases carry one version number for both SDKs: `X.Y.Z` for Python and `go/vX.Y.Z` for Go, on the same commit (for example `2.2.0` and `go/v2.2.0`). See [CHANGELOG.md](CHANGELOG.md).

To install the Python SDK from git rather than PyPI, point at the `python` folder:

```bash
pip install "zamp-sdk @ git+https://github.com/Zampfi/zamp-sdk.git@<tag>#subdirectory=python"
```

## License

[MIT](LICENSE)
