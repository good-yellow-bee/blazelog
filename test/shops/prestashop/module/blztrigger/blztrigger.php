<?php
// Throwaway PrestaShop module for BlazeLog trials. All data is invented.

if (!defined('_PS_VERSION_')) {
    exit;
}

if (file_exists(__DIR__ . '/src/Command/FailCommand.php')) {
    require_once __DIR__ . '/src/Command/FailCommand.php';
}

class BlzTrigger extends Module
{
    public function __construct()
    {
        $this->name = 'blztrigger';
        $this->tab = 'administration';
        $this->version = '1.0.0';
        $this->author = 'BlazeLog Trial';
        $this->need_instance = 0;

        parent::__construct();

        $this->displayName = 'BlazeLog Trigger';
        $this->description = 'Causes real PrestaShop errors for log-reading trials.';
    }

    public function install()
    {
        return parent::install();
    }

    public static function extractId()
    {
        if (!empty($_SERVER['PATH_INFO'])) {
            return basename($_SERVER['PATH_INFO']);
        }
        if (!empty($_GET['blz_id'])) {
            return (string) $_GET['blz_id'];
        }
        return 'unknown';
    }

    public static function note($id, $class, $file, $line)
    {
        file_put_contents(
            '/state/caused.jsonl',
            json_encode([
                'id' => $id,
                'time' => time(),
                'class' => $class,
                'file' => $file,
                'line' => $line,
            ]) . "\n",
            FILE_APPEND | LOCK_EX
        );
    }
}
