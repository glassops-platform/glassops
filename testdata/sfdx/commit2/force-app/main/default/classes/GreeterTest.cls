@IsTest
private class GreeterTest {
    @TestSetup
    static void makeData() {
        insert new Account(Name = 'Greeter test');
    }

    @IsTest
    static void greetsByName() {
        System.assertEquals('Hello, Ada!', Greeter.greet('Ada'));
        System.assertEquals(1, [SELECT COUNT() FROM Account WHERE Name = 'Greeter test']);
    }
}
