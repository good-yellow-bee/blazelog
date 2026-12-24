<?php
// A job of the command line, whose error nobody catches.
require __DIR__ . '/note.php';

ini_set('error_log', '/logs/php/error.log');
$id = $argv[1];
blz_throw(new RuntimeException("$id job failed"));
