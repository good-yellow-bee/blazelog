<?php
// Writes system.log and exception.log with Magento's own logger classes, without a shop.
require '/work/vendor/autoload.php';

use Magento\Framework\Logger\Handler;
use Magento\Framework\Logger\Monolog;

date_default_timezone_set('UTC'); // as Magento does
define('BP', '/tmp/magento');
mkdir(BP . '/var/log', 0777, true);

$driver = new Magento\Framework\Filesystem\Driver\File();
$logger = new Monolog('main', ['system' => new Handler\System($driver, new Handler\Exception($driver))]);

function deep($message)
{
    throw new RuntimeException($message, 0, new LogicException('previous cause'));
}

foreach (['Zażółć gęślą jaźń', "line one\n\nline three"] as $message) {
    try {
        deep($message);
    } catch (Exception $e) {
        $logger->critical($e);
        $logger->critical($e->getMessage(), ['exception' => $e]);
    }
}
$logger->error('Plain error text');
$logger->warning('With context', ['a' => ['b' => 1]]);
$logger->info('Information');

foreach (['system', 'exception'] as $name) {
    copy(BP . "/var/log/$name.log", "/out/magento-$name.txt");
}
