<?php
// Causes one error per request; the ID comes from the test bench.
class BenchException extends RuntimeException {}
function deep(string $m): never { throw new BenchException($m); }

$id = $_GET['id'] ?? 'none';
match ($_GET['c'] ?? '') {
    'fatal' => deep("$id Zażółć gęślą jaźń"),
    'lines' => deep("$id first line\nsecond line\n\nfourth line"),
    'warning' => trigger_error("$id something odd", E_USER_WARNING),
    'log' => error_log("$id custom message"),
    default => null,
};
