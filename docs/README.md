# Documents

Each page is one kind (tutorial, how-to, reference, explanation). A test
(`tools/doc_test.py`) checks that the reference pages match the code.

| Page | Kind | You want to |
|---|---|---|
| [install.md](install.md) | how-to | install on Talos |
| [use.md](use.md) | how-to | use a volume in a Deployment or StatefulSet, change its size |
| [production-checklist.md](production-checklist.md) | how-to | check before production |
| [troubleshooting.md](troubleshooting.md) | how-to | fix a message |
| [reference/flags.md](reference/flags.md) | reference | the flags of both programs |
| [reference/storageclass.md](reference/storageclass.md) | reference | the StorageClass parameters |
| [reference/chart-values.md](reference/chart-values.md) | reference | the chart values |
| [reference/metrics.md](reference/metrics.md) | reference | the metrics and the health endpoints |
| [reference/events.md](reference/events.md) | reference | the Events and the names (labels, annotations) |
| [explanation.md](explanation.md) | explanation | know how and why it works |
| [faq.md](faq.md) | explanation | short answers |
| [supported-versions.md](supported-versions.md) | reference | versions that were run |
| [testing.md](testing.md) | how-to | run the tests, see what was run |
| [gocyclo-baseline.md](gocyclo-baseline.md) | reference | the functions over the gocyclo limit that are not asked yet |
| [releasing.md](releasing.md) | how-to | make a release (maintainer) |
| [updating-rsync.md](updating-rsync.md) | how-to | change the version of the rsync in the agent image (maintainer) |
| [verifying-releases.md](verifying-releases.md) | how-to | check the signatures of a release |
| [security.md](security.md) | explanation | know what to expect, the threat model, the assurance case |
| [security-policies.md](security-policies.md) | reference | the rules for secrets, dependencies and findings |

The tutorial is the "Try it" part of the [README](../README.md).
