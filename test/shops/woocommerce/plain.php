<?php
// A script beside WordPress. It logs with the time zone of php.ini.
ini_set('error_log', '/logs/php/error.log');
$id = basename($_SERVER['PATH_INFO']);
$e = new RuntimeException("$id Zażółć gęślą jaźń");
file_put_contents('/state/caused.jsonl', json_encode(['id' => $id, 'time' => time(), 'class' => get_class($e),
    'file' => $e->getFile(), 'line' => $e->getLine()]) . "\n", FILE_APPEND | LOCK_EX);
throw $e;
