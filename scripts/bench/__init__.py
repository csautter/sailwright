"""Generic, adapter-based benchmark harness (stdlib only, Python 3.11+).

The core knows nothing about a particular build tool, hypervisor or guest OS.
Studies plug in as adapters (see ``scripts.bench.adapter``).
"""
