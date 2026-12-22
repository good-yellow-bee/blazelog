<?php
// Override in the throwaway shop: causes the error named in the request.
class IndexController extends IndexControllerCore
{
    public function initContent()
    {
        switch ($_GET['bench'] ?? '') {
            case 'shop':
                throw new PrestaShopException("Zażółć gęślą\nsecond line");
            case 'php':
                throw new RuntimeException('Plain exception');
        }
        parent::initContent();
    }
}
