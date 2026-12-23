<?php
// A script beside the application. It logs to the PHP error log with the time zone of php.ini.
require __DIR__ . '/note.php';

ini_set('error_log', '/logs/php/error.log');
$id = basename($_SERVER['PATH_INFO']);
blz_throw(new RuntimeException("$id Zażółć gęślą jaźń"));
