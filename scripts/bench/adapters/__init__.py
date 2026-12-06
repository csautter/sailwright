"""Built-in benchmark adapters.

Drop a module ``<name>.py`` in this package that defines an ``Adapter``
subclass decorated with ``@register_adapter`` and whose ``name`` equals the
module name. ``--adapter <name>`` (or ``"adapter": "<name>"`` in a matrix)
then imports it on demand; no core change is needed. Adapters that live
elsewhere can be selected with an importable ``package.module:ClassName`` path.
"""
