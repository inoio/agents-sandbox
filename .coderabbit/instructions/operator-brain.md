---
id: operator-brain
name: Operator brain documents
paths:
  - ".operator-shared/**"
---

Every index and spec needs a YAML `description` and `read_if`. Keep `catalog.md` in sync with the freeform files, grouped by subsystem.

`make brain-check` enforces: no plan citation from a spec, no shared document linking into the private partition, and a catalog entry for every catalogued path.
