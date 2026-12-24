<?php
// Must-use plugin of the throwaway shop: causes the error named in the request
// /index.php/<id>?blz=<kind>, in the way a broken plugin does. All data is invented.

/** Notes an error in /state, outside the logs, before it happens. */
function blz_note(string $id, string $class, string $file, int $line): void
{
    file_put_contents('/state/caused.jsonl', json_encode(['id' => $id, 'time' => time(), 'class' => $class,
        'file' => $file, 'line' => $line]) . "\n", FILE_APPEND | LOCK_EX);
}

/** Throws after noting where the log will say it happened: for a chain PHP names the first cause. */
function blz_throw(Throwable $e): never
{
    for ($first = $e; $first->getPrevious(); $first = $first->getPrevious());
    blz_note(strtok($first->getMessage(), ' '), get_class($first), $first->getFile(), $first->getLine());
    throw $e;
}

function blz_deep(string $id, int $frames): void
{
    $frames > 0 ? blz_deep($id, $frames - 1) : blz_throw(new RuntimeException("$id deep"));
}

/** A payment gateway whose provider refuses. It logs as WooCommerce asks plugins to. */
function blz_pay(string $id): void
{
    $gateway = new class extends WC_Payment_Gateway {
        public string $attempt = '';

        public function process_payment($order_id)
        {
            $order = wc_get_order($order_id);
            $names = implode(', ', array_map(fn($item) => $item->get_name(), $order->get_items()));
            try {
                throw new DomainException('Karta odrzucona');
            } catch (DomainException $e) {
                wc_get_logger()->error("$this->attempt {$e->getMessage()}: $names, {$order->get_billing_email()}\nkod: 51",
                    ['source' => 'blz-gateway', 'order_id' => $order_id, 'reason' => get_class($e)]);
            }
            return ['result' => 'failure'];
        }
    };
    $gateway->attempt = $id;
    $order = wc_create_order();
    $order->add_product(wc_get_product((int) file_get_contents('/state/product')));
    $order->set_billing_email('anna.nowak@example.com');
    $order->save();
    blz_note($id, '', '', 0);
    $gateway->process_payment($order->get_id());
}

function blz_cause(string $kind, string $id): void
{
    global $wpdb;
    switch ($kind) {
        case 'exception':
            $cause = new LogicException("$id Brak stanu dla jan.kowalski@example.com, tel. 600 100 200\n\npozycja 2");
            blz_throw(new RuntimeException("$id Nie zapisano zamówienia", 0, $cause));
        case 'deep':
            blz_deep($id, 5000);
        case 'polish': // an error in a file with Polish letters and a space in its path
            $folder = WP_CONTENT_DIR . '/uploads/zażółć gęślą';
            wp_mkdir_p($folder);
            file_put_contents("$folder/jaźń.php", '<?php throw new RuntimeException("$id Zażółć gęślą jaźń");');
            blz_note($id, 'RuntimeException', "$folder/jaźń.php", 1);
            include "$folder/jaźń.php";
            break;
        case 'latin2':
            blz_throw(new RuntimeException("$id " . (iconv('UTF-8', 'ISO-8859-2', 'Zażółć gęślą jaźń') ?: throw new LogicException('iconv failed'))));
        case 'warning':
            blz_note($id, '', __FILE__, __LINE__ + 1);
            echo [][$id];
            break;
        case 'deprecated':
            blz_note($id, '', __FILE__, __LINE__ + 1);
            trigger_error("$id old call", E_USER_DEPRECATED);
            break;
        case 'database':
            blz_note($id, '', '', 0);
            $wpdb->query("SELECT blz_missing, '$id Zażółć'\nFROM $wpdb->posts");
            break;
        case 'payment':
            blz_pay($id);
            break;
        case 'big':
            blz_note($id, '', '', 0);
            wc_get_logger()->error($id . str_repeat(' odpowiedź bramki', 60000), ['source' => 'blz-gateway']);
            break;
        case 'chunk': // about 60 KB, to fill the 5 MB of a WooCommerce log
            blz_note($id, '', '', 0);
            wc_get_logger()->error($id . str_repeat(' odpowiedź bramki', 3300), ['source' => 'blz-gateway']);
            break;
        case 'debug':
        case 'info':
            blz_note($id, '', '', 0);
            wc_get_logger()->log($kind, "$id step", ['source' => 'blz-gateway']);
            break;
        case 'text': // what plugins write without any level
            blz_note($id, '', '', 0);
            error_log("$id step done");
            break;
        case 'raw': // a plugin that writes into the folder of the logs in its own way
            blz_note($id, '', '', 0);
            error_log("$id no known format\n", 3, WP_CONTENT_DIR . "/uploads/wc-logs/blz-raw-$id.log");
            break;
        case 'cron': // runs in the next request to wp-cron.php
            wp_schedule_single_event(time() - 1, 'blz_job', [$id]);
            break;
    }
}

// The job of WP-Cron and of the command line: its error is not caught by anyone.
add_action('blz_job', fn(string $id) => blz_throw(new RuntimeException("$id job failed")));

add_action('wp_loaded', function () {
    if (isset($_GET['blz'])) {
        blz_cause($_GET['blz'], basename($_SERVER['PATH_INFO']));
        exit('done');
    }
});
