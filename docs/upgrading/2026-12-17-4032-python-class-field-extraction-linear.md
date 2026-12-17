# Code parsers: Python field extraction is linear in classes per file (#4032)

**What changed.** The Python parser's pass 1 field and composition step
(`extract::fields_and_composition`, used by Inventory and DeepWiki code
parsing) found each class's definition, and each `__init__`'s class, by
scanning every class in the file. It also checked class-level fields for
duplicates by scanning every field found so far. Its cost grew with the
square of the number of classes in one file: 3.7x per doubling at 32k
classes. It now indexes the classes once by name and checks duplicates
against a set. Pass 1 of a 32k-class file takes about 1.2 s instead of
8.4 s in a debug build. Smaller files speed up in proportion.

**What may differ.** Nothing in the output. The lookup still picks the
first class (breadth first) with the parent class's name, the only name the
old match (the parent's full name, or the part of it after any `.`) could
hit. Symbols, fields and relationships are unchanged.

**What to do.** Nothing. No configuration, API, contract or migration
change.
