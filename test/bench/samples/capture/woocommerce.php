<?php
// Must-use plugin of the throwaway shop: causes the error named in the request.
add_action('wp_loaded', function () {
    switch ($_GET['bench'] ?? '') {
        case 'fatal':
            throw new RuntimeException('Zażółć gęślą jaźń');
        case 'lines':
            throw new RuntimeException("line one\nline two");
        case 'warning':
            echo $undefinedVariable;
            exit;
        case 'database':
            global $wpdb;
            $wpdb->query("SELECT nothing\nFROM missing_table");
            exit;
        case 'logger':
            wc_get_logger()->error("Płatność odrzucona\nsecond line", ['source' => 'bench-gateway', 'order_id' => 12]);
            wc_get_logger()->error('Simple', ['source' => 'bench-gateway']);
            exit;
    }
});
