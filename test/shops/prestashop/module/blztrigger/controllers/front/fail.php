<?php
// Front controller: /index.php/<id>?fc=module&module=blztrigger&controller=fail&blz=<kind>

class BlzTriggerFailModuleFrontController extends ModuleFrontController
{
    public function initContent(): void
    {
        $kind = isset($_GET['blz']) ? (string) $_GET['blz'] : 'exception';
        $to = isset($_GET['to']) ? (string) $_GET['to'] : '';
        $id = BlzTrigger::extractId();
        $this->cause($kind, $id, $to);
        header('Content-Type: text/plain');
        echo 'done';
        exit;
    }

    private function throwWithNote(Throwable $e): void
    {
        for ($first = $e; $first->getPrevious(); $first = $first->getPrevious()) {
        }
        BlzTrigger::note(strtok($first->getMessage(), ' '), get_class($first), $first->getFile(), $first->getLine());
        throw $e;
    }

    private function deep(string $id, int $frames): void
    {
        if ($frames > 0) {
            $this->deep($id, $frames - 1);
            return;
        }
        $this->throwWithNote(new RuntimeException("$id deep"));
    }

    private function logMonolog(string $level, string $message): void
    {
        $file = _PS_ROOT_DIR_ . '/var/logs/prod.log';
        if (version_compare(_PS_VERSION_, '8.1.0', '>=')) {
            $file = _PS_ROOT_DIR_ . '/var/logs/prod-' . date('Y-m-d') . '.log';
        }
        $logger = new \Monolog\Logger('app');
        $logger->pushHandler(new \Monolog\Handler\StreamHandler($file, \Monolog\Logger::DEBUG));
        $logger->log($level, $message);
    }

    private function cause(string $kind, string $id, string $to = ''): void
    {
        if ($to === 'ps' && ($kind === 'exception' || $kind === 'polish')) {
            $kind = 'ps_exception';
        }
        switch ($kind) {
            case 'exception': // plain PHP exception -> Apache error log
                $cause = new LogicException("$id Brak stanu dla jan.kowalski@example.com, tel. 600 100 200\n\npozycja 2");
                $this->throwWithNote(new RuntimeException("$id Nie zapisano zamówienia", 0, $cause));
                break;

            case 'ps_exception': // PrestaShopException -> var/logs/<date>_exception.log
                $product = new Product((int) @file_get_contents('/state/product'), false, (int) Configuration::get('PS_LANG_DEFAULT'));
                $name = is_string($product->name) ? $product->name : 'Kubek „Zażółć gęślą jaźń”';
                $e = new PrestaShopException("$id Błąd zamówienia dla anna.nowak@example.com: $name\n\npozycja 2");
                BlzTrigger::note($id, 'PrestaShopException', $e->getFile(), $e->getLine());
                throw $e;

            case 'database': // bad SQL through Db -> exception.log
                BlzTrigger::note($id, '', '', 0);
                $sql = "SELECT `$id`, '$id Zażółć'\nFROM " . _DB_PREFIX_ . 'product';
                $db = Db::getInstance();
                try {
                    if (!$db->execute($sql)) {
                        throw new PrestaShopException($db->getMsgError() . "\n" . $sql);
                    }
                } catch (PrestaShopDatabaseException $e) {
                    throw new PrestaShopException($e->getMessage(), 0, $e);
                }
                break;

            case 'deep':
                $this->deep($id, 5000);
                break;

            case 'polish':
                $folder = _PS_ROOT_DIR_ . '/var/zażółć gęślą';
                if (!is_dir($folder)) {
                    mkdir($folder, 0777, true);
                }
                file_put_contents("$folder/jaźń.php", '<?php throw new RuntimeException("$id Zażółć gęślą jaźń");');
                BlzTrigger::note($id, 'RuntimeException', "$folder/jaźń.php", 1);
                include "$folder/jaźń.php";
                break;

            case 'latin2':
                $latin2 = iconv('UTF-8', 'ISO-8859-2', 'Zażółć gęślą jaźń');
                if ($latin2 === false) { // PHP 7.4 has no throw in an expression
                    throw new LogicException('iconv failed');
                }
                $this->throwWithNote(new RuntimeException("$id $latin2"));
                break;

            case 'warning':
                BlzTrigger::note($id, '', __FILE__, __LINE__ + 1);
                trigger_error("$id ostrzeżenie sklepu", E_USER_WARNING);
                break;

            case 'big':
                BlzTrigger::note($id, '', '', 0);
                error_log($id . str_repeat(' odpowiedź bramki', 60000));
                break;

            case 'debug':
            case 'info':
                BlzTrigger::note($id, '', '', 0);
                $this->logMonolog($kind, "$id step");
                break;

            case 'text':
                BlzTrigger::note($id, '', '', 0);
                error_log("$id step done");
                break;

            case 'raw':
                BlzTrigger::note($id, '', '', 0);
                $file = _PS_ROOT_DIR_ . "/var/logs/blz-raw-{$id}_exception.log";
                file_put_contents($file, "$id no known format\n", FILE_APPEND | LOCK_EX);
                break;
        }
    }
}
